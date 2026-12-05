// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package mcp

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/stpinkie/rhizome/pkg/config"
)

// envSecretResolver resolves "module:<id>:<key>" references in
// MCPServerConfig.EnvSecrets at spawn time — the same contract as
// pkg/acp's resolver, duplicated here because pkg/mcp cannot import the
// module manager without an import cycle. The daemon wires both to
// modules.Manager.ResolveEnvSecret.
var envSecretResolver atomic.Value // func(ref string) (string, error)

// SetEnvSecretResolver installs the spawn-time resolver for env_secrets
// references. Pass nil to clear (tests, CLI contexts without a daemon).
func SetEnvSecretResolver(fn func(ref string) (string, error)) {
	if fn == nil {
		envSecretResolver.Store(func(string) (string, error) {
			return "", fmt.Errorf("no env secret resolver installed")
		})
		return
	}
	envSecretResolver.Store(fn)
}

// ResolvedEnv returns the server's effective environment: literal Env
// entries overlaid with EnvSecrets resolved through the installed
// resolver. Fails closed on missing resolver or bad references.
func ResolvedEnv(cfg *config.MCPServerConfig) (map[string]string, error) {
	if cfg == nil {
		return nil, nil
	}
	env := make(map[string]string, len(cfg.Env)+len(cfg.EnvSecrets))
	for k, v := range cfg.Env {
		env[k] = v
	}
	if len(cfg.EnvSecrets) == 0 {
		return env, nil
	}
	resolver, _ := envSecretResolver.Load().(func(string) (string, error))
	if resolver == nil {
		return nil, fmt.Errorf("mcp env_secrets declared but no resolver is installed")
	}
	keys := make([]string, 0, len(cfg.EnvSecrets))
	for k := range cfg.EnvSecrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ref := cfg.EnvSecrets[k]
		v, err := resolver(ref)
		if err != nil {
			return nil, fmt.Errorf("mcp env_secrets %q (%s): %w", k, ref, err)
		}
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("mcp env_secrets %q (%s) resolved empty", k, ref)
		}
		env[k] = v
	}
	return env, nil
}
