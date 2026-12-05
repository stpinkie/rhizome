// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/sigverify"
)

// remoteCatalogTTL bounds how long a verified remote catalog is trusted
// before a refetch is attempted. It is a variable so tests can shorten it.
var remoteCatalogTTL = time.Hour

// maxCatalogBytes caps remote catalog + signature fetches — a catalog is a
// small JSON document; anything bigger is a mistake or an attack.
const maxCatalogBytes = 4 << 20

// remoteClient is a short-timeout client for catalog fetches — m.client's
// 5-minute timeout is sized for binary downloads, not index metadata.
var remoteClient = &http.Client{Timeout: 15 * time.Second}

// catalogCacheDir returns <RHIZOME_HOME>/catalog-cache (m.root is
// <home>/modules).
func (m *Manager) catalogCacheDir() string {
	return filepath.Join(filepath.Dir(m.root), "catalog-cache")
}

// mergedEntry pairs a catalog spec with its provenance. source is
// "embedded" for the baked-in catalog or "index:<name>" for a federated
// remote index (v0.20.0 Track 176).
type mergedEntry struct {
	spec   ModuleSpec
	remote bool
	source string
}

// mergedEntries returns the effective catalog: the embedded set first, then
// verified remote entries whose ids do not collide (embedded always wins —
// the remote cannot shadow the trust-rooted set).
func (m *Manager) mergedEntries(ctx context.Context) []mergedEntry {
	entries := make([]mergedEntry, 0, len(catalog)+8)
	seen := make(map[string]bool, len(catalog)+8)
	for _, spec := range catalog {
		entries = append(entries, mergedEntry{spec: spec, source: "embedded"})
		seen[spec.ID] = true
	}
	// First-wins across indexes in configured order; embedded always wins.
	for _, e := range m.remoteSpecs(ctx) {
		if seen[e.spec.ID] {
			m.publish("module.catalog.shadowed", map[string]any{
				"module": e.spec.ID, "index": e.source,
			})
			continue
		}
		seen[e.spec.ID] = true
		entries = append(entries, e)
	}
	return entries
}

// specs returns the merged catalog (embedded + verified remote).
func (m *Manager) specs() []ModuleSpec {
	entries := m.mergedEntries(context.Background())
	out := make([]ModuleSpec, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.spec)
	}
	return out
}

// lookupSpec resolves a module id against the merged catalog; the second
// return is the provenance ("embedded" or "index:<name>").
func (m *Manager) lookupSpec(id string) (ModuleSpec, string, bool) {
	for _, e := range m.mergedEntries(context.Background()) {
		if e.spec.ID == id {
			return e.spec, e.source, true
		}
	}
	return ModuleSpec{}, "", false
}

// LookupSpec resolves a module id against the merged catalog — the exported
// form for callers outside the package (config validation).
func (m *Manager) LookupSpec(id string) (ModuleSpec, bool) {
	spec, _, ok := m.lookupSpec(id)
	return spec, ok
}

// remoteSpecs fetches every configured index in order and returns verified
// specs tagged with their index provenance ("index:<name>"). Each index is
// verified against its own key — empty pubkey means the baked-in release
// key (first-party). Per-index failures are isolated: a rejected or
// unreachable index contributes nothing and never blocks the others.
// Merge precedence (embedded > earlier index > later index, first-wins)
// is applied by mergedEntries.
func (m *Manager) remoteSpecs(ctx context.Context) []mergedEntry {
	indexes := m.cfg.ModuleIndex.EffectiveIndexes()
	if len(indexes) == 0 {
		return nil
	}
	var out []mergedEntry
	for _, idx := range indexes {
		name := strings.TrimSpace(idx.Name)
		if name == "" {
			name = "default"
		}
		source := "index:" + name
		specs, err := m.fetchIndexSpecs(ctx, idx, source)
		if err != nil {
			m.publish("module.catalog.rejected", map[string]any{
				"index": name, "reason": err.Error(),
			})
			continue
		}
		for _, spec := range specs {
			out = append(out, mergedEntry{spec: spec, remote: true, source: source})
		}
		m.publish("module.catalog.index", map[string]any{
			"index": name, "modules": len(specs),
		})
	}
	return out
}

// fetchIndexSpecs downloads, verifies, caches, and parses one index's
// catalog. Trust failures (bad signature/schema/URL scheme) refuse the
// index outright; transport failures may serve that index's last verified
// cache regardless of age.
func (m *Manager) fetchIndexSpecs(
	ctx context.Context, idx config.ModuleIndexEntry, source string,
) ([]ModuleSpec, error) {
	cacheName := indexCacheName(idx)
	if data, sig, ok := m.readCatalogCache(cacheName, remoteCatalogTTL); ok {
		if specs, err := m.decodeVerifiedCatalog(data, sig, idx.Pubkey); err == nil {
			return specs, nil
		}
	}
	data, sig, err := m.fetchRemoteCatalog(ctx, idx.URL)
	if err != nil {
		// Signature/schema failures refuse outright; transport failures may
		// serve the last verified cache.
		if !isTrustFailure(err) {
			if data, sig, ok := m.readCatalogCache(cacheName, 0); ok {
				if specs, decErr := m.decodeVerifiedCatalog(data, sig, idx.Pubkey); decErr == nil {
					m.publish("module.catalog.stale", map[string]any{"index": source})
					return specs, nil
				}
			}
		}
		return nil, err
	}
	specs, err := m.decodeVerifiedCatalog(data, sig, idx.Pubkey)
	if err != nil {
		return nil, err
	}
	m.writeCatalogCache(cacheName, data, sig)
	return specs, nil
}

// indexCacheName sanitizes an index entry into a cache directory name —
// name when set, else a stable slug of the URL.
func indexCacheName(idx config.ModuleIndexEntry) string {
	if n := strings.TrimSpace(idx.Name); n != "" {
		return sanitizeCacheName(n)
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(idx.URL)))
	return "idx-" + hex.EncodeToString(sum[:])[:12]
}

// sanitizeCacheName keeps a cache dir name filesystem-safe.
func sanitizeCacheName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "index"
	}
	return out
}

// catalogTrustError marks catalog errors that mean "content is untrusted" —
// signature, schema, or scheme violations — as opposed to transport
// failures where a stale verified cache may still be served.
type catalogTrustError struct{ err error }

func (e catalogTrustError) Error() string { return e.err.Error() }
func (e catalogTrustError) Unwrap() error { return e.err }

func isTrustFailure(err error) bool {
	var tf catalogTrustError
	return errors.As(err, &tf)
}

// fetchRemoteCatalog downloads catalog.json + catalog.json.sig from the
// configured index URL. The URL must be HTTPS (loopback excepted, for
// tests); the raw catalog bytes are returned for byte-exact signature
// verification.
func (m *Manager) fetchRemoteCatalog(ctx context.Context, base string) (data, sig []byte, err error) {
	if !strings.HasPrefix(base, "https://") && !isLoopbackURL(base) {
		return nil, nil, catalogTrustError{fmt.Errorf("module_index.url must be HTTPS: %s", redactURL(base))}
	}
	base = strings.TrimSuffix(base, "/")
	if data, err = fetchBounded(ctx, base+"/catalog.json"); err != nil {
		return nil, nil, fmt.Errorf("catalog fetch: %w", err)
	}
	if sig, err = fetchBounded(ctx, base+"/catalog.json.sig"); err != nil {
		return nil, nil, fmt.Errorf("catalog signature fetch: %w", err)
	}
	return data, sig, nil
}

// fetchBounded GETs a URL into memory with a hard size cap.
func fetchBounded(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := remoteClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", redactURL(url), resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
}

// decodeVerifiedCatalog verifies sig over data and parses the envelope.
// sig is the base64 *text* of the signature, as carried in catalog.json.sig.
// pubkeyB64 selects the per-index key (empty = baked-in release key).
func (m *Manager) decodeVerifiedCatalog(data, sig []byte, pubkeyB64 string) ([]ModuleSpec, error) {
	if err := sigverify.VerifyWithKey(data, strings.TrimSpace(string(sig)), pubkeyB64); err != nil {
		return nil, catalogTrustError{err}
	}
	specs, err := parseCatalogEnvelope(data)
	if err != nil {
		return nil, catalogTrustError{err}
	}
	return specs, nil
}

// readCatalogCache returns cached catalog + signature bytes for one index
// when they exist and are younger than maxAge (0 = any age — the
// stale-serve path).
func (m *Manager) readCatalogCache(name string, maxAge time.Duration) (data, sig []byte, ok bool) {
	dir := filepath.Join(m.catalogCacheDir(), name)
	st, err := os.Stat(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return nil, nil, false
	}
	if maxAge > 0 && time.Since(st.ModTime()) > maxAge {
		return nil, nil, false
	}
	//nolint:gosec // G304: dir is our own catalog-cache under RHIZOME_HOME.
	if data, err = os.ReadFile(filepath.Join(dir, "catalog.json")); err != nil {
		return nil, nil, false
	}
	//nolint:gosec // G304: dir is our own catalog-cache under RHIZOME_HOME.
	if sig, err = os.ReadFile(filepath.Join(dir, "catalog.json.sig")); err != nil {
		return nil, nil, false
	}
	return data, sig, true
}

// writeCatalogCache persists verified catalog + signature bytes for one
// index.
func (m *Manager) writeCatalogCache(name string, data, sig []byte) {
	dir := filepath.Join(m.catalogCacheDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "catalog.json"), data, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "catalog.json.sig"), sig, 0o600)
}

// RefreshIndex drops cached catalogs — pass an index name to clear just
// that index, "" for all. The next lookup refetches and re-verifies.
func (m *Manager) RefreshIndex(name string) error {
	root := m.catalogCacheDir()
	if name != "" {
		return os.RemoveAll(filepath.Join(root, sanitizeCacheName(name)))
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
	return nil
}

// IndexInfo describes one configured catalog index for `module index list`.
type IndexInfo struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Pubkey  string `json:"pubkey,omitempty"` // "builtin" when empty
	Cached  bool   `json:"cached"`
	Modules int    `json:"modules,omitempty"`
}

// ListIndexes reports the effective index configuration plus cache state.
func (m *Manager) ListIndexes() []IndexInfo {
	indexes := m.cfg.ModuleIndex.EffectiveIndexes()
	out := make([]IndexInfo, 0, len(indexes))
	for _, idx := range indexes {
		name := strings.TrimSpace(idx.Name)
		if name == "" {
			name = "default"
		}
		info := IndexInfo{
			Name:   name,
			URL:    idx.URL,
			Pubkey: idx.Pubkey,
		}
		if info.Pubkey == "" {
			info.Pubkey = "builtin"
		}
		cacheName := indexCacheName(idx)
		if data, sig, ok := m.readCatalogCache(cacheName, 0); ok {
			if specs, err := m.decodeVerifiedCatalog(data, sig, idx.Pubkey); err == nil {
				info.Cached = true
				info.Modules = len(specs)
			}
		}
		out = append(out, info)
	}
	return out
}

// redactURL strips any userinfo and query from a URL for error/event text —
// index URLs may embed credentials or key-like path parameters.
func redactURL(raw string) string {
	if i := strings.Index(raw, "?"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.Index(raw, "@"); i >= 0 {
		if j := strings.LastIndex(raw[:i], "//"); j >= 0 {
			raw = raw[:j+2] + "***@" + raw[i+1:]
		}
	}
	return raw
}
