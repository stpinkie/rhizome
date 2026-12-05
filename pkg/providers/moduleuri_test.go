// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package providers

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func TestResolveAPIBaseModuleURI(t *testing.T) {
	SetModuleEndpointResolver(func(id, provideType string, autostart bool) (string, error) {
		if id != "llama-cpp" {
			t.Fatalf("resolver got id %q", id)
		}
		if !autostart {
			t.Fatal("autostart flag not propagated")
		}
		return "http://127.0.0.1:8080/v1", nil
	})
	t.Cleanup(func() { SetModuleEndpointResolver(nil) })

	cfg := &config.ModelConfig{
		Model:           "llama-cpp/test-model",
		APIBase:         "module://llama-cpp",
		ModuleAutostart: true,
	}
	got, err := ResolveAPIBase(cfg)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("api base = %q", got)
	}
}

func TestResolveAPIBaseModuleURIErrors(t *testing.T) {
	SetModuleEndpointResolver(func(id, _ string, _ bool) (string, error) {
		return "", fmt.Errorf("module %q is not running", id)
	})
	t.Cleanup(func() { SetModuleEndpointResolver(nil) })

	cfg := &config.ModelConfig{Model: "m", APIBase: "module://llama-cpp"}
	_, err := ResolveAPIBase(cfg)
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("expected module error, got %v", err)
	}

	// No resolver installed → explicit error, never silent fallback.
	SetModuleEndpointResolver(nil)
	if _, err := ResolveAPIBase(cfg); err == nil ||
		!strings.Contains(err.Error(), "resolver") {
		t.Fatalf("expected resolver error, got %v", err)
	}
}
