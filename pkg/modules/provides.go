// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"fmt"
	"strings"

	"github.com/stpinkie/rhizome/pkg/config"
)

// ModuleURIScheme is the consumer contract prefix: api_base (and future
// endpoint fields) of the form "module://<id>" resolve through the
// module's provides declarations instead of naming a host:port directly.
const ModuleURIScheme = "module://"

// IsModuleURI reports whether raw is a module:// reference.
func IsModuleURI(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), ModuleURIScheme)
}

// ModuleIDFromURI extracts the module id from a module:// URI. The URI
// carries only the module id — the provide type is implied by the
// consuming surface (openai_compatible for LLM api_base, etc.).
func ModuleIDFromURI(raw string) (string, error) {
	rest := strings.TrimPrefix(strings.TrimSpace(raw), ModuleURIScheme)
	rest = strings.Trim(rest, "/")
	if rest == "" || strings.ContainsAny(rest, "/?#") {
		return "", fmt.Errorf("invalid module URI %q — expected module://<id>", raw)
	}
	return rest, nil
}

// ResolveProvideEndpoint expands a provide's endpoint template against the
// module's effective field values. Pure config — no process state. Secrets
// are never substituted into URLs.
func (m *Manager) resolveProvideTemplate(spec ModuleSpec, p ProvideSpec) (string, error) {
	fields := m.resolvedFields(spec, false)
	return expand(p.Endpoint, fields), nil
}

// checkProvideUsable enforces the read-only contract: the module must be
// enabled, and — when a supervisor is attached — running for process
// kinds. Autostart (opt-in on the consumer binding) may start an
// ondemand module first.
func (m *Manager) checkProvideUsable(spec ModuleSpec, autostart bool) error {
	mc := m.moduleConfig(spec.ID)
	if !mc.Enabled {
		return fmt.Errorf(
			"module %q provides a surface but is disabled — run `rhizome module enable %s`",
			spec.ID, spec.ID)
	}
	if m.sup == nil || spec.Kind == KindConfig {
		return nil
	}
	if m.sup.IsRunning(spec.ID) {
		return nil
	}
	if autostart && spec.Kind == KindOnDemand {
		if err := m.sup.Start(spec.ID); err != nil {
			return fmt.Errorf("module %q autostart failed: %w", spec.ID, err)
		}
		return nil
	}
	return fmt.Errorf(
		"module %q is not running — start it (`rhizome module start %s`) or set module_autostart on the binding",
		spec.ID, spec.ID)
}

// ResolveProvideEndpoint resolves "module://<id>" for a consumer surface
// to a concrete endpoint URL. typ selects the provide type
// (ProvideOpenAICompatible for model api_base, ProvideOpenAIAudio for
// transcription endpoints, …). autostart permits starting an ondemand
// module on first use — callers pass the consumer binding's opt-in.
//
// Errors name the module — resolution never falls back silently.
func (m *Manager) ResolveProvideEndpoint(rawURI, typ string, autostart bool) (string, error) {
	id, err := ModuleIDFromURI(rawURI)
	if err != nil {
		return "", err
	}
	spec, _, ok := m.lookupSpec(id)
	if !ok {
		return "", fmt.Errorf("module %q is not in the catalog", id)
	}
	provides := spec.ProvidesOfType(typ)
	if typ == "" {
		// Untyped resolution (generic endpoint consumers): first
		// endpoint-bearing provide wins, declaration order.
		for _, p := range spec.Provides {
			if p.Endpoint != "" {
				provides = append(provides, p)
				break
			}
		}
	}
	if len(provides) == 0 {
		return "", fmt.Errorf("module %q does not provide %q", id, typ)
	}
	if err := m.checkProvideUsable(spec, autostart); err != nil {
		return "", err
	}
	endpoint, err := m.resolveProvideTemplate(spec, provides[0])
	if err != nil {
		return "", err
	}
	if endpoint == "" {
		return "", fmt.Errorf("module %q provide %q has an empty endpoint", id, typ)
	}
	return endpoint, nil
}

// ResolveProvideEndpointFromConfig is the daemonless variant: it resolves
// against an explicit config without supervisor state — suitable for CLI
// paths and tests. home is the RHIZOME_HOME root (config.GetHome()); the
// merged catalog (embedded + verified remote) is consulted. Running-state
// and autostart checks are skipped (there is no supervisor to ask);
// disabled modules and missing provides still error.
func ResolveProvideEndpointFromConfig(home string, cfg *config.Config, rawURI, typ string) (string, error) {
	mgr := NewManager(home, cfg, nil, nil)
	return mgr.ResolveProvideEndpoint(rawURI, typ, false)
}
