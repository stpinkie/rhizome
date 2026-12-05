// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stpinkie/rhizome/pkg/config"
)

// twoReleaseSpec returns a managed spec with pins 1.0.0 and 2.0.0 (newest
// last, matching catalog convention).
func twoReleaseSpec(id string) ModuleSpec {
	spec := testSpec(id)
	spec.Install.Releases = []ReleasePin{
		{Version: "1.0.0", SHA256: map[string]string{Platform(): "deadbeef"}},
		{Version: "2.0.0", SHA256: map[string]string{Platform(): "deadbeef"}},
	}
	return spec
}

// serveReleases points downloadBaseURL at a test server that serves a
// distinct tar.gz per version and records which versions were fetched.
func serveReleases(t *testing.T, spec *ModuleSpec) {
	t.Helper()
	assets := map[string][]byte{}
	for i := range spec.Install.Releases {
		r := &spec.Install.Releases[i]
		asset := buildTarGz(t, map[string]string{"testbin": "#!/bin/sh\n"})
		sum := sha256.Sum256(asset)
		r.SHA256 = map[string]string{Platform(): hex.EncodeToString(sum[:])}
		assets[r.Version] = asset
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for v, asset := range assets {
			if strings.Contains(r.URL.Path, v) {
				_, _ = w.Write(asset)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	old := downloadBaseURL
	downloadBaseURL = srv.URL
	t.Cleanup(func() { downloadBaseURL = old })
}

func TestUpdateAvailable(t *testing.T) {
	spec := twoReleaseSpec("m1")
	registerTestSpec(t, spec)
	mgr, _, _ := newTestManager(t, &config.Config{})

	latest, avail := mgr.UpdateAvailable(spec, "1.0.0")
	if !avail || latest != "2.0.0" {
		t.Fatalf("expected update to 2.0.0, got latest=%q avail=%v", latest, avail)
	}
	if _, avail := mgr.UpdateAvailable(spec, "2.0.0"); avail {
		t.Fatal("installed latest but update reported available")
	}
	if _, avail := mgr.UpdateAvailable(spec, ""); avail {
		t.Fatal("uninstalled module reported update available")
	}

	detect := testSpec("m2")
	detect.Install.Method = "detect"
	if _, avail := mgr.UpdateAvailable(detect, "1.0.0"); avail {
		t.Fatal("detect method reported update available")
	}
}

func TestUpdateInstallFlipAndRollback(t *testing.T) {
	spec := twoReleaseSpec("m1")
	registerTestSpec(t, spec)
	serveReleases(t, &spec)
	// registerTestSpec stored a copy — repoint the catalog entry's digests.
	catalog[0].Install.Releases = spec.Install.Releases

	mgr, _, _ := newTestManager(t, &config.Config{})

	if err := mgr.Install(t.Context(), "m1", "1.0.0"); err != nil {
		t.Fatalf("Install 1.0.0: %v", err)
	}
	res, err := mgr.Update(t.Context(), "m1", "")
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Changed || res.From != "1.0.0" || res.To != "2.0.0" {
		t.Fatalf("unexpected update result: %+v", res)
	}
	if got := mgr.installedVersion("m1"); got != "2.0.0" {
		t.Fatalf("current = %q, want 2.0.0", got)
	}

	// Second update is a no-op.
	res, err = mgr.Update(t.Context(), "m1", "")
	if err != nil || res.Changed {
		t.Fatalf("expected no-op update, got %+v err=%v", res, err)
	}

	prev, err := mgr.Rollback("m1")
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if prev != "1.0.0" || mgr.installedVersion("m1") != "1.0.0" {
		t.Fatalf("rollback → %q, current=%q", prev, mgr.installedVersion("m1"))
	}
}

func TestUpdateRejectsUnmanaged(t *testing.T) {
	spec := testSpec("m1")
	spec.Install.Method = "detect"
	registerTestSpec(t, spec)
	mgr, _, _ := newTestManager(t, &config.Config{})
	if _, err := mgr.Update(t.Context(), "m1", ""); err == nil ||
		!strings.Contains(err.Error(), "managed releases") {
		t.Fatalf("expected managed-method refusal, got %v", err)
	}
	if _, err := mgr.Rollback("m1"); err == nil {
		t.Fatal("expected rollback refusal for detect method")
	}
}

func TestUpdateGCKeepsTwo(t *testing.T) {
	spec := twoReleaseSpec("m1")
	registerTestSpec(t, spec)
	serveReleases(t, &spec)
	catalog[0].Install.Releases = spec.Install.Releases

	mgr, _, _ := newTestManager(t, &config.Config{})
	if err := mgr.Install(t.Context(), "m1", "1.0.0"); err != nil {
		t.Fatalf("Install 1.0.0: %v", err)
	}
	// Fabricate an older third version dir to exercise GC.
	oldDir := filepath.Join(mgr.Dir("m1"), "0.9.0")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Make 0.9.0 the oldest by modtime.
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(oldDir, past, past)

	if _, err := mgr.Update(t.Context(), "m1", "2.0.0"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	versions, err := mgr.InstalledVersions("m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("expected keep-2 retention, got %v", versions)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatal("old version dir survived GC")
	}
	if mgr.installedVersion("m1") != "2.0.0" {
		t.Fatal("current clobbered by GC")
	}
}
