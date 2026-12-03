package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// recordPath returns the persistence path for a scope's lease record.
func recordPath(dir, scope string) string {
	return filepath.Join(dir, scope+".json")
}

// LoadRecord reads the persisted lease record for scope. Returns
// (nil, nil) when no record exists — unheld is a valid state, not an error.
func LoadRecord(dir, scope string) (*LeaseRecord, error) {
	data, err := os.ReadFile(recordPath(dir, scope))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("lease: read record %s: %w", scope, err)
	}
	var r LeaseRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("lease: parse record %s: %w", scope, err)
	}
	return &r, nil
}

// SaveRecord atomically persists the record (tmp + rename, 0600).
func SaveRecord(dir, scope string, r *LeaseRecord) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := recordPath(dir, scope) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, recordPath(dir, scope))
}

// ErrRecordRegression is returned when a candidate record does not
// supersede the persisted one — prevents epoch rollback on restart or
// replayed gossip.
var ErrRecordRegression = errors.New("lease: record does not supersede persisted")

// AcceptRecord persists r when it supersedes the stored record and returns
// the effective record. This is the single funnel for all record updates —
// Acquire, Renew, Release, and gossip all pass through here so regression
// checks cannot be bypassed. Signature verification is the caller's job
// (the lease pubkey is per-holder and resolved by the wire layer) — this
// function only enforces ordering and persistence.
func AcceptRecord(dir, scope string, r *LeaseRecord) (*LeaseRecord, error) {
	existing, err := LoadRecord(dir, scope)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		if err := SaveRecord(dir, scope, r); err != nil {
			return nil, err
		}
		return r, nil
	}
	if r.Newer(existing) {
		if err := SaveRecord(dir, scope, r); err != nil {
			return nil, err
		}
		return r, nil
	}
	if existing.Newer(r) || r.Hash() == existing.Hash() {
		return existing, nil
	}
	// Equal epoch, equal holder — lineage updates only:
	//   release: Released flips false→true (un-release is impossible
	//            at the same epoch; re-acquisition needs epoch+1)
	//   renewal: later ExpiresAt, or same ExpiresAt when properly chained
	//            (PrevRecord = hash of the stored record) with a newer
	//            IssuedAt — covers sub-second renewals where second-
	//            granularity expiry can't advance
	// Anything else at the same epoch+holder is fork evidence.
	if r.Epoch == existing.Epoch && r.Holder == existing.Holder {
		chained := r.PrevRecord == existing.Hash()
		renewal := !r.Released && !existing.Released &&
			(r.ExpiresAt > existing.ExpiresAt ||
				(r.ExpiresAt == existing.ExpiresAt && chained && r.IssuedAt >= existing.IssuedAt))
		release := r.Released && !existing.Released
		switch {
		case release || renewal:
			if err := SaveRecord(dir, scope, r); err != nil {
				return nil, err
			}
			return r, nil
		case r.ExpiresAt == existing.ExpiresAt && r.Released == existing.Released && !chained:
			return nil, ErrRecordRegression
		default:
			return existing, nil
		}
	}
	// Equal epoch, different holder was already decided by Newer()'s
	// peer-ID tie-break — unreachable in practice, stored wins.
	return existing, nil
}
