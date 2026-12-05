// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package mcp

import (
	"fmt"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func TestResolvedEnvMCP(t *testing.T) {
	SetEnvSecretResolver(func(ref string) (string, error) {
		if ref == "module:m:api_key" {
			return "sekrit", nil
		}
		return "", fmt.Errorf("unknown ref")
	})
	t.Cleanup(func() { SetEnvSecretResolver(nil) })

	cfg := &config.MCPServerConfig{
		Env:        map[string]string{"A": "1"},
		EnvSecrets: map[string]string{"KEY": "module:m:api_key"},
	}
	env, err := ResolvedEnv(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if env["KEY"] != "sekrit" || env["A"] != "1" {
		t.Fatalf("env = %v", env)
	}

	SetEnvSecretResolver(nil)
	if _, err := ResolvedEnv(cfg); err == nil {
		t.Fatal("expected error without resolver")
	}
}
