// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package acp

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/stpinkie/rhizome/pkg/config"
)

// envSecretResolver resolves "module:<id>:<key>" references in
// ACPAgentConfig.EnvSecrets at spawn time. The daemon wires it to the
// module manager so generated bindings can carry module secrets (e.g. a
// provider API key) without persisting them in config.json. Nil means no
// resolver is installed — bindings that declare env_secrets fail closed.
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

// ResolvedEnv returns the binding's effective environment: literal Env
// entries overlaid with EnvSecrets resolved through the installed
// resolver. A binding with env_secrets and no resolver (or an
// unresolvable reference) returns an error — the spawn must not silently
// drop a declared credential.
func ResolvedEnv(binding *config.ACPAgentConfig) (map[string]string, error) {
	if binding == nil {
		return nil, nil
	}
	env := make(map[string]string, len(binding.Env)+len(binding.EnvSecrets))
	for k, v := range binding.Env {
		env[k] = v
	}
	if len(binding.EnvSecrets) == 0 {
		return env, nil
	}
	resolver, _ := envSecretResolver.Load().(func(string) (string, error))
	if resolver == nil {
		return nil, fmt.Errorf("agents.list acp.env_secrets declared but no resolver is installed")
	}
	keys := make([]string, 0, len(binding.EnvSecrets))
	for k := range binding.EnvSecrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ref := binding.EnvSecrets[k]
		v, err := resolver(ref)
		if err != nil {
			return nil, fmt.Errorf("acp env_secrets %q (%s): %w", k, ref, err)
		}
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("acp env_secrets %q (%s) resolved empty", k, ref)
		}
		env[k] = v
	}
	return env, nil
}
