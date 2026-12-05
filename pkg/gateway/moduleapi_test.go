// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/modules"
)

// Track 180: /modules/indexes exposes federated catalog index state and
// cache refresh on the daemon gateway; "indexes" is a reserved module id.
func TestModuleIndexesEndpoints(t *testing.T) {
	home := t.TempDir()
	cfg := &config.Config{
		ModuleIndex: config.ModuleIndexConfig{
			Enabled: true,
			URL:     "https://index.example/catalog/",
			Indexes: []config.ModuleIndexEntry{
				{
					Name: "community", URL: "https://community.example/catalog/",
					Pubkey: "cHVia2V5",
				},
			},
		},
	}
	mgr := modules.NewManager(home, cfg, nil, nil)
	SetModuleManager(mgr)
	t.Cleanup(func() { SetModuleManager(nil) })

	h := newModuleHandler("tok")
	auth := func(r *http.Request) { r.Header.Set("Authorization", "Bearer tok") }

	// GET /modules/indexes — singular URL folds into "default", the
	// explicit entry keeps its name and inline pubkey.
	req := httptest.NewRequest(http.MethodGet, "/modules/indexes", nil)
	auth(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET indexes: %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Indexes []modules.IndexInfo `json:"indexes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Indexes) != 1 || list.Indexes[0].Name != "community" {
		t.Fatalf("indexes = %+v, want the configured entry", list.Indexes)
	}
	if list.Indexes[0].Pubkey != "cHVia2V5" {
		t.Fatalf("pubkey = %q", list.Indexes[0].Pubkey)
	}

	// POST /modules/indexes refresh — clears the (empty) cache cleanly.
	req = httptest.NewRequest(http.MethodPost, "/modules/indexes",
		strings.NewReader(`{"action":"refresh","index":"community"}`))
	auth(req)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST refresh: %d %s", rec.Code, rec.Body)
	}

	// Unknown action on the reserved id is refused.
	req = httptest.NewRequest(http.MethodPost, "/modules/indexes",
		strings.NewReader(`{"action":"install"}`))
	auth(req)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST install on indexes: %d, want 400", rec.Code)
	}
}
