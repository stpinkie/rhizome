// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package providers

import (
	"fmt"
	"strings"
	"sync"
)

// moduleScheme is the consumer contract prefix: api_base values of the
// form "module://<id>" resolve through the module's provides declaration
// (pkg/modules) instead of naming a host:port directly. The canonical
// helpers live in pkg/modules; this package cannot import it (modules →
// utils → providers would cycle), so the prefix is duplicated here.
const moduleScheme = "module://"

// Provide-type names consumers pass to the resolver — mirrors the
// reserved-type registry in pkg/modules (duplicated to keep this package
// import-cycle-free; values must match ProvideSpec.Type strings).
const (
	ProvideTypeOpenAICompatible = "openai_compatible"
	ProvideTypeOpenAIAudio      = "openai_audio"
	ProvideTypeACPAgent         = "acp_agent"
	ProvideTypeMCPServer        = "mcp_server"
)

// ModuleEndpointResolver resolves a module id referenced by a module://
// api_base to a concrete endpoint URL. provideType selects the provides
// declaration (openai_compatible for LLM endpoints, openai_audio for
// transcription, …); autostart carries the consumer binding's
// module_autostart opt-in — resolvers with a supervisor may start an
// ondemand module on first use. Implementations must return an error
// naming the module on failure — never a silent fallback.
type ModuleEndpointResolver func(moduleID, provideType string, autostart bool) (string, error)

var (
	moduleResolverMu sync.RWMutex
	moduleResolver   ModuleEndpointResolver
)

// SetModuleEndpointResolver installs the resolver used for module://
// api_base values — the daemon wires a supervisor-backed Manager resolver
// at startup. When unset, module:// api_base values fail with an explicit
// error rather than resolving silently.
func SetModuleEndpointResolver(fn ModuleEndpointResolver) {
	moduleResolverMu.Lock()
	defer moduleResolverMu.Unlock()
	moduleResolver = fn
}

func currentModuleResolver() ModuleEndpointResolver {
	moduleResolverMu.RLock()
	defer moduleResolverMu.RUnlock()
	return moduleResolver
}

// resolveModuleAPIBase expands a module:// api_base through the installed
// resolver. provideType selects the provides declaration; autostart comes
// from the model binding's module_autostart.
func resolveModuleAPIBase(apiBase, provideType string, autostart bool) (string, error) {
	rest := strings.TrimPrefix(strings.TrimSpace(apiBase), moduleScheme)
	rest = strings.Trim(rest, "/")
	if rest == "" || strings.ContainsAny(rest, "/?#") {
		return "", fmt.Errorf("invalid module URI %q — expected module://<id>", apiBase)
	}
	resolve := currentModuleResolver()
	if resolve == nil {
		return "", fmt.Errorf(
			"api_base %q: module:// resolution requires a running daemon "+
				"(no module endpoint resolver configured)", apiBase)
	}
	endpoint, err := resolve(rest, provideType, autostart)
	if err != nil {
		return "", fmt.Errorf("api_base %q: %w", apiBase, err)
	}
	return endpoint, nil
}

// IsModuleAPIBase reports whether apiBase uses the module:// scheme —
// exported for consumers outside the provider factory (e.g. pkg/audio/asr
// selecting an openai_audio transcriber).
func IsModuleAPIBase(apiBase string) bool {
	return strings.HasPrefix(strings.TrimSpace(apiBase), moduleScheme)
}
