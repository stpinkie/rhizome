// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package web3

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// seedSent writes a StatusSent entry directly (Submit forces StatusPending)
// with the broadcast bookkeeping the reconciler consumes.
func seedSent(t *testing.T, s *PendingStore, e *PendingEntry) {
	t.Helper()
	f, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	e.Status = StatusSent
	f.Entries = append(f.Entries, e)
	if err := s.write(f); err != nil {
		t.Fatal(err)
	}
}

func TestReconcile_ConfirmsReceipt(t *testing.T) {
	dir := t.TempDir()
	s := OpenPendingStore(dir)
	sent := time.Now().Add(-time.Minute).UTC()
	seedSent(t, s, &PendingEntry{
		ID: "p1", Kind: KindSend, From: testKeyOneAddr, TxHash: "0xabc",
		RawTx: "0xdeadbeef", SentAt: &sent, CreatedAt: sent,
	})

	var sawReceipt bool
	srv := rpcServer(t, func(method string, _ json.RawMessage, _ uint64) (any, *RPCError) {
		switch method {
		case "eth_getTransactionReceipt":
			sawReceipt = true
			return map[string]any{
				"status": "0x1", "blockNumber": "0x10", "gasUsed": "0x5208",
			}, nil
		default:
			t.Fatalf("unexpected method %q", method)
			return nil, nil
		}
	})
	defer srv.Close()

	r := NewPendingReconciler(s, NewStaticProvider(srv.URL, ""))
	stats, err := r.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Checked != 1 || stats.Confirmed != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if !sawReceipt {
		t.Fatal("eth_getTransactionReceipt never called")
	}
	e, err := s.Get("p1")
	if err != nil {
		t.Fatal(err)
	}
	if e.ConfirmedAt == nil || e.ConfirmedBlock != 0x10 {
		t.Fatalf("confirmed bookkeeping missing: %+v", e)
	}
}

func TestReconcile_ResubmitsIdenticalTx(t *testing.T) {
	dir := t.TempDir()
	s := OpenPendingStore(dir)
	sent := time.Now().Add(-10 * time.Minute).UTC()
	seedSent(t, s, &PendingEntry{
		ID: "p1", Kind: KindSend, From: testKeyOneAddr, TxHash: "0xfeed",
		RawTx: "0xcafe", SentAt: &sent, CreatedAt: sent,
	})

	var sends int
	srv := rpcServer(t, func(method string, params json.RawMessage, _ uint64) (any, *RPCError) {
		switch method {
		case "eth_getTransactionReceipt":
			return nil, nil // still pending
		case "eth_sendRawTransaction":
			sends++
			var hexTx string
			if err := json.Unmarshal(params, &[]any{&hexTx}); err != nil {
				// params is an array — decode properly below
			}
			var arr []string
			if err := json.Unmarshal(params, &arr); err != nil {
				t.Fatalf("decode params: %v", err)
			}
			if arr[0] != "0xcafe" {
				t.Fatalf("resent payload %q, want stored bytes 0xcafe", arr[0])
			}
			return "0xfeed", nil
		default:
			t.Fatalf("unexpected method %q", method)
			return nil, nil
		}
	})
	defer srv.Close()

	r := NewPendingReconciler(s, NewStaticProvider(srv.URL, ""))
	stats, err := r.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Resent != 1 || sends != 1 {
		t.Fatalf("stats = %+v sends = %d", stats, sends)
	}
	// Thermostat: a second tick inside resendAfter must not resend.
	stats, err = r.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Resent != 0 || sends != 1 {
		t.Fatalf("thermostat violated: stats = %+v sends = %d", stats, sends)
	}
	e, err := s.Get("p1")
	if err != nil {
		t.Fatal(err)
	}
	if e.ResendCount != 1 || e.LastResendAt == nil {
		t.Fatalf("resend bookkeeping missing: %+v", e)
	}
}

func TestReconcile_RespectsMaxResends(t *testing.T) {
	dir := t.TempDir()
	s := OpenPendingStore(dir)
	sent := time.Now().Add(-time.Hour).UTC()
	seedSent(t, s, &PendingEntry{
		ID: "p1", Kind: KindSend, From: testKeyOneAddr, TxHash: "0xfeed",
		RawTx: "0xcafe", SentAt: &sent, CreatedAt: sent, ResendCount: 99,
	})

	var sends int
	srv := rpcServer(t, func(method string, _ json.RawMessage, _ uint64) (any, *RPCError) {
		switch method {
		case "eth_getTransactionReceipt":
			return nil, nil
		case "eth_sendRawTransaction":
			sends++
			return "0xfeed", nil
		default:
			t.Fatalf("unexpected method %q", method)
			return nil, nil
		}
	})
	defer srv.Close()

	r := NewPendingReconciler(s, NewStaticProvider(srv.URL, ""))
	if _, err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sends != 0 {
		t.Fatalf("resent %d times past maxResends", sends)
	}
}

func TestReconcile_IgnoresNonSentEntries(t *testing.T) {
	dir := t.TempDir()
	s := OpenPendingStore(dir)
	// Approved (not yet broadcast) entries are not the reconciler's job.
	e, err := s.Submit(&PendingEntry{
		Kind: KindSend, From: testKeyOneAddr, TxHash: "",
		Summary: "queued",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(e.ID, true, "cli"); err != nil {
		t.Fatal(err)
	}

	srv := rpcServer(t, func(method string, _ json.RawMessage, _ uint64) (any, *RPCError) {
		t.Fatalf("unexpected call %q", method)
		return nil, nil
	})
	defer srv.Close()

	r := NewPendingReconciler(s, NewStaticProvider(srv.URL, ""))
	stats, err := r.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Checked != 0 {
		t.Fatalf("checked = %d, want 0", stats.Checked)
	}
}
