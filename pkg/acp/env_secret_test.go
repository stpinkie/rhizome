// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package acp

import (
	"fmt"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func TestResolvedEnvLiteralOnly(t *testing.T) {
	b := &config.ACPAgentConfig{Env: map[string]string{"A": "1"}}
	env, err := ResolvedEnv(b)
	if err != nil {
		t.Fatal(err)
	}
	if env["A"] != "1" || len(env) != 1 {
		t.Fatalf("env = %v", env)
	}
}

func TestResolvedEnvSecrets(t *testing.T) {
	SetEnvSecretResolver(func(ref string) (string, error) {
		if ref == "module:m:api_key" {
			return "sekrit", nil
		}
		return "", fmt.Errorf("unknown ref %q", ref)
	})
	t.Cleanup(func() { SetEnvSecretResolver(nil) })

	b := &config.ACPAgentConfig{
		Env:        map[string]string{"A": "1"},
		EnvSecrets: map[string]string{"KEY": "module:m:api_key"},
	}
	env, err := ResolvedEnv(b)
	if err != nil {
		t.Fatal(err)
	}
	if env["KEY"] != "sekrit" || env["A"] != "1" {
		t.Fatalf("env = %v", env)
	}
}

func TestResolvedEnvSecretsNoResolver(t *testing.T) {
	SetEnvSecretResolver(nil)
	b := &config.ACPAgentConfig{
		EnvSecrets: map[string]string{"KEY": "module:m:api_key"},
	}
	if _, err := ResolvedEnv(b); err == nil {
		t.Fatal("expected error without resolver")
	}
}

func TestResolvedEnvSecretsBadRef(t *testing.T) {
	SetEnvSecretResolver(func(string) (string, error) { return "", fmt.Errorf("nope") })
	t.Cleanup(func() { SetEnvSecretResolver(nil) })
	b := &config.ACPAgentConfig{
		EnvSecrets: map[string]string{"KEY": "module:m:api_key"},
	}
	if _, err := ResolvedEnv(b); err == nil {
		t.Fatal("expected resolver error to propagate")
	}
}
