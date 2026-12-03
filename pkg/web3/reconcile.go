// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package web3

import (
	"context"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/stpinkie/rhizome/pkg/logger"
)

// Pending reconciliation (A4 tx lifecycle): broadcasts can be dropped by
// the mempool or the RPC reply can be lost after the tx landed. The
// reconciler sweeps StatusSent entries on an interval and:
//
//   - marks ConfirmedAt/ConfirmedBlock when a receipt appears;
//   - re-broadcasts the *stored signed bytes* (RawTx) when the tx is still
//     unconfirmed past resendAfter — same nonce, same hash, so this is a
//     same-nonce retry and never a replacement/RBF;
//   - stops resubmitting after maxResends (the entry stays StatusSent —
//     it was broadcast; confirmation is an endpoint question, not a queue
//     state change).
//
// Entries written before RawTx tracking have no bytes to resend; the
// sweep still confirms them when a receipt appears.

const (
	reconcileDefaultInterval  = 60 * time.Second
	reconcileDefaultResendAft = 2 * time.Minute
	reconcileDefaultMaxResend = 8
)

// ReconcileStats summarizes one sweep for logs/tests.
type ReconcileStats struct {
	Checked   int `json:"checked"`
	Confirmed int `json:"confirmed"`
	Resent    int `json:"resent"`
	Errors    int `json:"errors"`
}

// PendingReconciler periodically reconciles broadcast transactions.
type PendingReconciler struct {
	store      *PendingStore
	provider   *Provider
	interval   time.Duration
	resendAft  time.Duration
	maxResends int
}

// NewPendingReconciler builds the sweep with production defaults.
func NewPendingReconciler(store *PendingStore, provider *Provider) *PendingReconciler {
	return &PendingReconciler{
		store:      store,
		provider:   provider,
		interval:   reconcileDefaultInterval,
		resendAft:  reconcileDefaultResendAft,
		maxResends: reconcileDefaultMaxResend,
	}
}

// Run ticks until ctx is done.
func (r *PendingReconciler) Run(ctx context.Context) {
	if r == nil || r.store == nil || r.provider == nil {
		return
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stats, err := r.Tick(ctx)
			if err != nil {
				logger.DebugCF("web3", "pending reconcile tick failed", map[string]any{
					"error": err.Error(),
				})
				continue
			}
			if stats.Checked > 0 {
				logger.InfoCF("web3", "pending reconcile tick", map[string]any{
					"checked":   stats.Checked,
					"confirmed": stats.Confirmed,
					"resent":    stats.Resent,
					"errors":    stats.Errors,
				})
			}
		}
	}
}

// Tick runs one reconciliation pass over every StatusSent entry.
func (r *PendingReconciler) Tick(ctx context.Context) (ReconcileStats, error) {
	var stats ReconcileStats
	if r == nil || r.store == nil || r.provider == nil {
		return stats, nil
	}
	entries, err := r.store.SentBroadcasts()
	if err != nil {
		return stats, err
	}
	stats.Checked = len(entries)
	now := time.Now()
	for _, e := range entries {
		if e.TxHash == "" {
			continue
		}
		receipt, rerr := r.receipt(ctx, e.TxHash)
		if rerr != nil {
			stats.Errors++
			continue // endpoint hiccup — retry next tick
		}
		if receipt != nil {
			if cerr := r.store.ConfirmSent(e.ID, receipt.BlockNumber); cerr != nil {
				stats.Errors++
			}
			stats.Confirmed++
			continue
		}
		// Still unconfirmed — maybe resubmit the identical signed tx.
		if e.RawTx == "" || e.ResendCount >= r.maxResends {
			continue
		}
		sent := e.SentAt
		if sent == nil {
			sent = &e.CreatedAt
		}
		if last := e.LastResendAt; last != nil && now.Sub(*last) < r.resendAft {
			continue // thermostat: don't hammer the mempool
		}
		if now.Sub(*sent) < r.resendAft {
			continue
		}
		if err := r.resubmit(ctx, e); err != nil {
			stats.Errors++
			logger.DebugCF("web3", "pending resend failed", map[string]any{
				"pending_id": e.ID,
				"tx_hash":    e.TxHash,
				"error":      err.Error(),
			})
			continue
		}
		stats.Resent++
	}
	return stats, nil
}

// receipt fetches eth_getTransactionReceipt; nil means still pending.
func (r *PendingReconciler) receipt(ctx context.Context, txHash string) (*Receipt, error) {
	raw, err := r.provider.Call(ctx, "eth_getTransactionReceipt", []any{txHash})
	if err != nil {
		return nil, err
	}
	return DecodeReceipt(raw)
}

// resubmit re-broadcasts the stored signed bytes. The hash is fixed by
// the signature, so the returned hash must equal the recorded TxHash —
// a mismatch means the entry is inconsistent and is surfaced, not
// silently rescheduled.
func (r *PendingReconciler) resubmit(ctx context.Context, e *PendingEntry) error {
	raw, err := hex.DecodeString(trimHexPrefix(e.RawTx))
	if err != nil {
		return fmt.Errorf("decode raw_tx: %w", err)
	}
	hash, err := SendRawTransaction(ctx, r.provider, raw)
	if err != nil {
		return err
	}
	if hash != e.TxHash {
		return fmt.Errorf("resend hash %s != recorded %s", hash, e.TxHash)
	}
	return r.store.NoteResent(e.ID)
}

// SentBroadcasts returns a snapshot of StatusSent entries that carry a
// tx hash — the reconciler's work set.
func (s *PendingStore) SentBroadcasts() ([]*PendingEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]*PendingEntry, 0)
	for _, e := range f.Entries {
		if e.Status == StatusSent && e.TxHash != "" {
			cp := *e
			out = append(out, &cp)
		}
	}
	return out, nil
}

// ConfirmSent records first-seen confirmation for a broadcast entry.
func (s *PendingStore) ConfirmSent(id string, block uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return err
	}
	e := findPending(f, id)
	if e == nil || e.Status != StatusSent {
		return nil
	}
	now := s.clock()
	e.ConfirmedAt = &now
	e.ConfirmedBlock = block
	return s.write(f)
}

// NoteResent records a same-nonce resubmission.
func (s *PendingStore) NoteResent(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return err
	}
	e := findPending(f, id)
	if e == nil || e.Status != StatusSent {
		return nil
	}
	now := s.clock()
	e.ResendCount++
	e.LastResendAt = &now
	return s.write(f)
}

func trimHexPrefix(s string) string {
	if len(s) > 2 && s[:2] == "0x" {
		return s[2:]
	}
	return s
}
