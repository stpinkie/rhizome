package agent

import (
	"context"

	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/session"
)

// Context-aware session reads. Stores backed by session-home (and the
// JSONL backend) implement these so turn-critical paths can distinguish a
// real persistence failure — including a stale replica with an unreachable
// home — from an empty session.

type sessionHistoryReader interface {
	GetHistoryContext(ctx context.Context, key string) ([]providers.Message, error)
}

type sessionSummaryReader interface {
	GetSummaryContext(ctx context.Context, key string) (string, error)
}

// sessionHistory reads history, preferring the error-returning variant.
func sessionHistory(ctx context.Context, st session.SessionStore, key string) ([]providers.Message, error) {
	if st == nil {
		return nil, nil
	}
	if r, ok := st.(sessionHistoryReader); ok {
		return r.GetHistoryContext(ctx, key)
	}
	return st.GetHistory(key), nil
}

// sessionSummary reads the summary, preferring the error-returning variant.
func sessionSummary(ctx context.Context, st session.SessionStore, key string) (string, error) {
	if st == nil {
		return "", nil
	}
	if r, ok := st.(sessionSummaryReader); ok {
		return r.GetSummaryContext(ctx, key)
	}
	return st.GetSummary(key), nil
}
