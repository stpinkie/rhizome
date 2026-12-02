package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/pkg/web3"
)

// signingForwardExecutor is the holder side of signing replication
// (docs/design/lease-resume.md §8): a non-holder's ExecuteApproved gate
// forwards the full PendingEntry here; we mirror it into the local queue
// (durable idempotency via ErrPendingIDExists — the double-broadcast
// guard), execute with this node's seed-derived wallet keys, and return
// the outcome. Same-mnemonic devices derive identical keys, so no key
// material ever crosses the wire.
func signingForwardExecutor(
	stack *web3.SigningStack, provider *web3.Provider,
) func(context.Context, peer.ID, string, []byte) (json.RawMessage, error) {
	return func(ctx context.Context, from peer.ID, op string, payload []byte) (json.RawMessage, error) {
		if op != "execute" {
			return nil, fmt.Errorf("unsupported signing op %q", op)
		}
		var e web3.PendingEntry
		if err := json.Unmarshal(payload, &e); err != nil {
			return nil, fmt.Errorf("decode forwarded entry: %w", err)
		}
		if e.Kind == "" || !web3.IsAddress(e.From) {
			return nil, fmt.Errorf("malformed forwarded entry %q", e.ID)
		}
		if !e.ExpiresAt.IsZero() && time.Now().After(e.ExpiresAt) {
			return nil, fmt.Errorf("forwarded request %s expired", e.ID)
		}

		done, err := stack.Pending.ExecuteForwarded(
			ctx, &e, stack.Wallets, provider, stack.Ledger,
			"lease-forward:"+from.String(),
		)
		if err != nil {
			return nil, err
		}
		// Terminal record with a recorded failure → propagate it so the
		// sender marks its entry failed with the same reason.
		if done.Error != "" {
			return nil, errors.New(done.Error)
		}
		switch done.Status {
		case web3.StatusSent, web3.StatusDone:
			return json.Marshal(web3.SigningForwardResult{
				TxHash: done.TxHash, Result: done.Result,
			})
		default:
			// Still approved/pending/expired — no outcome to report.
			return nil, fmt.Errorf("forwarded entry %s is %s", e.ID, done.Status)
		}
	}
}
