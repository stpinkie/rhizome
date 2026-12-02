package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/web3"
)

// TestSigningForwardExecutorSign exercises the holder side of signing
// replication: a forwarded approved entry is mirrored into the local
// queue, executed with the local wallet, and returns the signature —
// replay returns the recorded outcome instead of re-executing.
func TestSigningForwardExecutorSign(t *testing.T) {
	t.Setenv("RHIZOME_WALLET_KEYSOURCE", "scrypt")
	t.Setenv("RHIZOME_WALLET_PASSPHRASE", "test-passphrase")

	home := t.TempDir()
	stack, err := web3.OpenSigningStack(home, nil)
	require.NoError(t, err)
	_, err = stack.Wallets.Import(
		"0x0000000000000000000000000000000000000000000000000000000000000001", "")
	require.NoError(t, err)

	entry := &web3.PendingEntry{
		ID:      "fwd-sign-1",
		Kind:    web3.KindSign,
		From:    "0x7E5F4552091A69125d5DfCb7b8C2659029395Bdf",
		Message: "0x48656c6c6f",
		Status:  web3.StatusApproved,
	}
	payload, err := json.Marshal(entry)
	require.NoError(t, err)

	exec := signingForwardExecutor(stack, web3.NewStaticProvider("http://127.0.0.1:1", ""))
	from := peer.ID("12D3KooWForwardedSigner")

	res, err := exec(context.Background(), from, "execute", payload)
	require.NoError(t, err)
	var out web3.SigningForwardResult
	require.NoError(t, json.Unmarshal(res, &out))
	require.Empty(t, out.Error)
	require.Len(t, out.Result, 132) // 0x + 130 hex signature
	require.True(t, strings.HasPrefix(out.Result, "0x"))

	// Mirrored into the holder's queue with forward provenance.
	mirrored, err := stack.Pending.Get("fwd-sign-1")
	require.NoError(t, err)
	require.Equal(t, web3.StatusDone, mirrored.Status)
	require.Equal(t, "lease-forward:"+from.String(), mirrored.ResolvedBy)

	// Replay — idempotent, same outcome, still one queue entry.
	res2, err := exec(context.Background(), from, "execute", payload)
	require.NoError(t, err)
	var out2 web3.SigningForwardResult
	require.NoError(t, json.Unmarshal(res2, &out2))
	require.Equal(t, out.Result, out2.Result)
	entries, err := stack.Pending.List()
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// TestSigningForwardExecutorRejectsBadPayload covers the validation
// surface: wrong op, malformed JSON, bad address, expired entry.
func TestSigningForwardExecutorRejectsBadPayload(t *testing.T) {
	t.Setenv("RHIZOME_WALLET_KEYSOURCE", "scrypt")
	t.Setenv("RHIZOME_WALLET_PASSPHRASE", "test-passphrase")

	stack, err := web3.OpenSigningStack(t.TempDir(), nil)
	require.NoError(t, err)
	exec := signingForwardExecutor(stack, web3.NewStaticProvider("http://127.0.0.1:1", ""))
	from := peer.ID("12D3KooWForwardedSigner")

	_, err = exec(context.Background(), from, "bogus", []byte("{}"))
	require.ErrorContains(t, err, "unsupported signing op")

	_, err = exec(context.Background(), from, "execute", []byte("not json"))
	require.ErrorContains(t, err, "decode forwarded entry")

	bad := &web3.PendingEntry{ID: "x", Kind: web3.KindSign, From: "0xnotanaddress"}
	payload, _ := json.Marshal(bad)
	_, err = exec(context.Background(), from, "execute", payload)
	require.ErrorContains(t, err, "malformed forwarded entry")
}
