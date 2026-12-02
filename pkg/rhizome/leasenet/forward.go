package leasenet

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

// ForwardExecutor runs a proxied write on the lease-holder (design §8).
// op is the surface verb ("fs_write", "config_save", ...), payload the
// canonical bytes the sender's gate received. It returns an optional
// result payload for the caller.
type ForwardExecutor func(ctx context.Context, from peer.ID, op string, payload []byte) (json.RawMessage, error)

// RegisterForwarder installs the executor for a scope on this node —
// only meaningful on the lease-holder; the daemon wires surface executors
// at startup (fs writes, config saves; signing stays local-only in v1).
func (m *Manager) RegisterForwarder(scope string, fn ForwardExecutor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.forwardExecutors == nil {
		m.forwardExecutors = make(map[string]ForwardExecutor)
	}
	m.forwardExecutors[scope] = fn
}

// forwardSigPayload is the canonical bytes a ForwardWrite signature
// covers: domain | scope | epoch | op | payload.
func forwardSigPayload(scope string, epoch uint64, op string, payload []byte) []byte {
	out := make([]byte, 0, len(scope)+len(op)+len(payload)+32)
	out = append(out, []byte("rhizome-lease-forward\x00")...)
	out = append(out, scope...)
	out = append(out, 0)
	out = append(out, fmt.Sprintf("%d", epoch)...)
	out = append(out, 0)
	out = append(out, op...)
	out = append(out, 0)
	out = append(out, payload...)
	return out
}

// ForwardWrite proxies a fenced write to the current holder of scope
// (design §8): the request carries the sender's believed epoch and a
// signature by the sender's lease key — proof of origin, not authority.
// The holder verifies both, commits the write to its chain, executes it,
// and returns the result. On a stale_epoch reject the sender's record is
// behind — refresh it from the rejecting holder and retry once rather
// than failing the write on a recoverable lag.
func (m *Manager) ForwardWrite(
	ctx context.Context, scope, op string, payload []byte,
) (json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		m.mu.Lock()
		rec := m.records[scope]
		m.mu.Unlock()
		if rec == nil || rec.Released {
			return nil, fmt.Errorf("leasenet: no lease record for %s", scope)
		}
		if rec.Holder == m.cfg.PeerID {
			return nil, errors.New("leasenet: local node is the holder")
		}
		if m.transport == nil {
			return nil, errors.New("leasenet: no transport")
		}
		holder, err := peer.Decode(rec.Holder)
		if err != nil {
			return nil, fmt.Errorf("leasenet: bad holder id: %w", err)
		}

		sig := ed25519.Sign(m.cfg.LeasePriv, forwardSigPayload(scope, rec.Epoch, op, payload))
		resp, err := m.transport.Call(ctx, holder, Request{
			Op:           OpForwardWrite,
			Scope:        scope,
			WriteOp:      op,
			WritePayload: base64.StdEncoding.EncodeToString(payload),
			WriteSig:     hex.EncodeToString(sig),
			WriteEpoch:   rec.Epoch,
			LeasePub:     m.pubHex(),
			Keys:         m.keysSnapshot(),
		})
		if err != nil {
			return nil, err
		}
		if resp.OK {
			return resp.Result, nil
		}
		if attempt == 0 && strings.HasPrefix(resp.Error, "stale_epoch:") &&
			m.refreshRecordFrom(ctx, holder, scope) {
			continue
		}
		return nil, errors.New(resp.Error)
	}
	return nil, errors.New("leasenet: forward write retry exhausted")
}

// refreshRecordFrom pulls the scope's current record from a peer that
// just rejected a write as stale — the freshest authority view available
// — and accepts it locally. Returns false when no usable record came
// back (caller surfaces the original rejection).
func (m *Manager) refreshRecordFrom(ctx context.Context, from peer.ID, scope string) bool {
	resp, err := m.transport.Call(ctx, from, Request{Op: OpLeaseState, Scope: scope})
	if err != nil || !resp.OK {
		return false
	}
	for i := range resp.Records {
		r := &resp.Records[i]
		if r.Scope != scope {
			continue
		}
		eff, err := lease.AcceptRecord(m.cfg.Dir, scope, r)
		if err != nil {
			return false
		}
		m.mu.Lock()
		m.records[scope] = eff
		m.mu.Unlock()
		return true
	}
	return false
}

// handleForwardWrite verifies a proxied write and executes it locally.
// Checks: sender's lease signature over the canonical payload, epoch
// equality with the current record (stale epoch → reject, design §8),
// then chain-commit + executor dispatch. ctx is the transport's
// daemon-lifetime context bounded per-execution — libp2p streams carry
// no per-request ctx, so client cancel does not propagate; shutdown does.
func (m *Manager) handleForwardWrite(ctx context.Context, from peer.ID, req Request) Response {
	reject := func(msg string) Response {
		return Response{OK: false, Error: msg}
	}

	m.mu.Lock()
	rec := m.records[req.Scope]
	exec := m.forwardExecutors[req.Scope]
	m.mu.Unlock()
	if rec == nil || rec.Released || rec.Holder != m.cfg.PeerID {
		return reject("not the lease holder")
	}
	if !rec.ValidAt(m.now().Unix()) {
		return reject("lease expired")
	}
	if req.WriteEpoch != rec.Epoch {
		return reject(fmt.Sprintf("stale_epoch: sender epoch %d, current %d",
			req.WriteEpoch, rec.Epoch))
	}
	sig, err := hex.DecodeString(req.WriteSig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return reject("bad write signature")
	}
	pub, ok := m.pubFor(from.String())
	if !ok {
		return reject("unknown sender lease key")
	}
	payload, err := base64.StdEncoding.DecodeString(req.WritePayload)
	if err != nil {
		return reject("bad write payload encoding")
	}
	if !ed25519.Verify(pub, forwardSigPayload(req.Scope, req.WriteEpoch, req.WriteOp, payload), sig) {
		return reject("invalid write signature")
	}
	if exec == nil {
		return reject(fmt.Sprintf("no executor for scope %q", req.Scope))
	}

	// Commit the forwarded write to the scope chain under our epoch,
	// then execute. The chain entry is the authority record; executor
	// failure is reported but the admission stands.
	if _, err := m.AppendEntry(req.Scope, "forward:"+req.WriteOp,
		leasegate.HashPayload(req.Scope, req.WriteOp, payload)); err != nil {
		return reject(fmt.Sprintf("chain append: %v", err))
	}
	execCtx, cancel := context.WithTimeout(ctx, forwardTimeout)
	defer cancel()
	res, err := exec(execCtx, from, req.WriteOp, payload)
	if err != nil {
		return reject(err.Error())
	}
	return Response{OK: true, Result: res}
}
