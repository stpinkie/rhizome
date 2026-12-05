// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func newACPTestManager(t *testing.T) (*Manager, *config.Config) {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Config{}
	mgr := NewManager(home, cfg, nil, func(*config.Config) error { return nil })
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	return mgr, cfg
}

func geminiSpec(t *testing.T, mgr *Manager) ModuleSpec {
	t.Helper()
	spec, _, ok := mgr.lookupSpec("gemini-cli")
	if !ok {
		t.Fatal("gemini-cli not in catalog")
	}
	return spec
}

func TestSyncModuleProvidesMaterializesAgent(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := geminiSpec(t, mgr)
	if err := mgr.markInstalled(spec.ID, "0.72.0"); err != nil {
		t.Fatal(err)
	}
	cfg.Modules = config.ModulesConfig{
		spec.ID: {Enabled: true},
	}
	if err := mgr.syncModuleProvides(spec, true); err != nil {
		t.Fatalf("syncModuleProvides: %v", err)
	}
	if len(cfg.Agents.List) != 1 {
		t.Fatalf("agents.list len = %d, want 1", len(cfg.Agents.List))
	}
	a := cfg.Agents.List[0]
	if a.ID != "gemini-cli" || a.GeneratedBy != "gemini-cli" {
		t.Fatalf("unexpected agent entry: %+v", a)
	}
	if a.ACP == nil || a.ACP.Command != "node" {
		t.Fatalf("unexpected acp binding: %+v", a.ACP)
	}
	wantArg := filepath.ToSlash(filepath.Join(mgr.Dir(spec.ID), "0.72.0", "package", "bundle", "gemini.js"))
	found := false
	for _, arg := range a.ACP.Args {
		if filepath.ToSlash(arg) == wantArg {
			found = true
		}
	}
	if !found {
		t.Fatalf("args %v missing %q", a.ACP.Args, wantArg)
	}
	if a.ACP.EnvSecrets["GEMINI_API_KEY"] != "module:gemini-cli:api_key" {
		t.Fatalf("env_secrets = %v", a.ACP.EnvSecrets)
	}
	if len(a.ACP.Env) != 0 {
		t.Fatalf("secret must not land in plain env: %v", a.ACP.Env)
	}
}

func TestSyncModuleProvidesDisableRemoves(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := geminiSpec(t, mgr)
	_ = mgr.markInstalled(spec.ID, "0.72.0")
	cfg.Modules = config.ModulesConfig{spec.ID: {Enabled: true}}
	if err := mgr.syncModuleProvides(spec, true); err != nil {
		t.Fatal(err)
	}
	if err := mgr.syncModuleProvides(spec, false); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents.List) != 0 {
		t.Fatalf("disable should remove generated entry, got %+v", cfg.Agents.List)
	}
}

func TestMaterializeACPAgentForeignCollision(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := geminiSpec(t, mgr)
	_ = mgr.markInstalled(spec.ID, "0.72.0")
	cfg.Agents.List = append(cfg.Agents.List, config.AgentConfig{
		ID: "gemini-cli", Name: "hand-written",
	})
	if err := mgr.syncModuleProvides(spec, true); err == nil {
		t.Fatal("expected fail-closed collision error")
	}
}

func TestMaterializeACPAgentRefreshesOwnEntry(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := geminiSpec(t, mgr)
	_ = mgr.markInstalled(spec.ID, "0.72.0")
	cfg.Modules = config.ModulesConfig{spec.ID: {Enabled: true}}
	if err := mgr.syncModuleProvides(spec, true); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale generated entry — reconcile must refresh, not dup.
	cfg.Agents.List[0].Name = "stale"
	if err := mgr.ReconcileProvides(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents.List) != 1 {
		t.Fatalf("reconcile duplicated entry: %+v", cfg.Agents.List)
	}
	if cfg.Agents.List[0].Name == "stale" {
		t.Fatal("reconcile did not refresh generated entry")
	}
}

func TestReconcileProvidesSweepsOrphaned(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	cfg.Agents.List = append(cfg.Agents.List,
		config.AgentConfig{ID: "gemini-cli", GeneratedBy: "gemini-cli"},
		config.AgentConfig{ID: "mine", Name: "hand-written"},
	)
	// Module not enabled → generated entry swept, hand-written kept.
	if err := mgr.ReconcileProvides(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents.List) != 1 || cfg.Agents.List[0].ID != "mine" {
		t.Fatalf("sweep wrong: %+v", cfg.Agents.List)
	}
}

func TestResolveEnvSecret(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := geminiSpec(t, mgr)
	sec := config.SecureString{}
	if err := sec.UnmarshalText([]byte("test-key-123")); err != nil {
		t.Fatal(err)
	}
	cfg.Modules = config.ModulesConfig{
		spec.ID: {Secrets: map[string]config.SecureString{"api_key": sec}},
	}
	v, err := mgr.ResolveEnvSecret("module:gemini-cli:api_key")
	if err != nil {
		t.Fatalf("ResolveEnvSecret: %v", err)
	}
	if v != "test-key-123" {
		t.Fatalf("got %q", v)
	}
	if _, err := mgr.ResolveEnvSecret("module:gemini-cli:port"); err == nil {
		t.Fatal("expected error for non-secret field")
	}
	if _, err := mgr.ResolveEnvSecret("bogus"); err == nil {
		t.Fatal("expected error for malformed ref")
	}
}
