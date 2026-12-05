// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"path/filepath"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func fsSpec(t *testing.T, mgr *Manager) ModuleSpec {
	t.Helper()
	spec, _, ok := mgr.lookupSpec("mcp-filesystem")
	if !ok {
		t.Fatal("mcp-filesystem not in catalog")
	}
	return spec
}

func TestSyncModuleProvidesMaterializesMCPServer(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := fsSpec(t, mgr)
	if err := mgr.markInstalled(spec.ID, "2.4.1"); err != nil {
		t.Fatal(err)
	}
	cfg.Modules = config.ModulesConfig{spec.ID: {Enabled: true}}
	if err := mgr.syncModuleProvides(spec, true); err != nil {
		t.Fatalf("syncModuleProvides: %v", err)
	}
	srv, ok := cfg.Tools.MCP.Servers["mcp-filesystem"]
	if !ok {
		t.Fatalf("servers = %v", cfg.Tools.MCP.Servers)
	}
	if !srv.Enabled || srv.GeneratedBy != "mcp-filesystem" || srv.Type != "stdio" {
		t.Fatalf("unexpected entry: %+v", srv)
	}
	if srv.Command != "node" {
		t.Fatalf("command = %q", srv.Command)
	}
	wantArg := filepath.ToSlash(filepath.Join(mgr.Dir(spec.ID), "2.4.1", "package", "dist", "index.js"))
	found := false
	for _, arg := range srv.Args {
		if filepath.ToSlash(arg) == wantArg {
			found = true
		}
	}
	if !found {
		t.Fatalf("args %v missing %q", srv.Args, wantArg)
	}
	// serve_dir default resolved to module-local data dir.
	foundDir := false
	for _, arg := range srv.Args {
		if filepath.ToSlash(arg) == filepath.ToSlash(filepath.Join(mgr.Dir(spec.ID), "data")) {
			foundDir = true
		}
	}
	if !foundDir {
		t.Fatalf("args %v missing serve_dir", srv.Args)
	}
}

func TestSyncModuleProvidesMCPDisableRemoves(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := fsSpec(t, mgr)
	_ = mgr.markInstalled(spec.ID, "2.4.1")
	cfg.Modules = config.ModulesConfig{spec.ID: {Enabled: true}}
	if err := mgr.syncModuleProvides(spec, true); err != nil {
		t.Fatal(err)
	}
	if err := mgr.syncModuleProvides(spec, false); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tools.MCP.Servers) != 0 {
		t.Fatalf("disable should remove generated server, got %v", cfg.Tools.MCP.Servers)
	}
}

func TestMaterializeMCPServerForeignCollision(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	spec := fsSpec(t, mgr)
	_ = mgr.markInstalled(spec.ID, "2.4.1")
	cfg.Tools.MCP.Servers = map[string]config.MCPServerConfig{
		"mcp-filesystem": {Enabled: true, Command: "handwritten"},
	}
	if err := mgr.syncModuleProvides(spec, true); err == nil {
		t.Fatal("expected fail-closed collision error")
	}
}

func TestReconcileProvidesSweepsOrphanedMCPServer(t *testing.T) {
	mgr, cfg := newACPTestManager(t)
	cfg.Tools.MCP.Servers = map[string]config.MCPServerConfig{
		"mcp-filesystem": {Enabled: true, GeneratedBy: "mcp-filesystem"},
		"mine":           {Enabled: true, Command: "x"},
	}
	if err := mgr.ReconcileProvides(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tools.MCP.Servers) != 1 {
		t.Fatalf("sweep wrong: %v", cfg.Tools.MCP.Servers)
	}
	if _, ok := cfg.Tools.MCP.Servers["mine"]; !ok {
		t.Fatal("hand-written server must be kept")
	}
}
