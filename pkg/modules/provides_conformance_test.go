// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import "testing"

// Track 178: conformance checklist over the reserved provide-types.
// Each reserved type must (a) accept a minimal valid declaration,
// (b) reject a declaration missing its required fields, and (c) leave
// unknown types ignored — the forward-compatibility contract.

func TestProvideConformance_ReservedTypes(t *testing.T) {
	cases := []struct {
		name    string
		provide ProvideSpec
		wantErr bool
	}{
		{
			"openai_compatible ok",
			ProvideSpec{Type: ProvideOpenAICompatible, Endpoint: "http://127.0.0.1:{port}/v1"},
			false,
		},
		{"openai_compatible missing endpoint", ProvideSpec{Type: ProvideOpenAICompatible}, true},
		{"openai_audio ok", ProvideSpec{Type: ProvideOpenAIAudio, Endpoint: "http://127.0.0.1:{port}/v1/audio"}, false},
		{"openai_audio missing endpoint", ProvideSpec{Type: ProvideOpenAIAudio}, true},
		{"acp_agent ok", ProvideSpec{Type: ProvideACPAgent, AgentID: "a", Command: []string{"bin", "--acp"}}, false},
		{"acp_agent missing agent_id", ProvideSpec{Type: ProvideACPAgent, Command: []string{"bin"}}, true},
		{"acp_agent missing command", ProvideSpec{Type: ProvideACPAgent, AgentID: "a"}, true},
		{"mcp_server ok", ProvideSpec{Type: ProvideMCPServer, Command: []string{"npx", "srv"}}, false},
		{"mcp_server missing command", ProvideSpec{Type: ProvideMCPServer}, true},
		{"unknown type ignored", ProvideSpec{Type: "future_surface", Endpoint: "x"}, false},
		{"empty type rejected", ProvideSpec{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := ModuleSpec{ID: "conf-mod", Provides: []ProvideSpec{tc.provide}}
			err := validateProvides(spec.ID, spec.Provides)
			if tc.wantErr && err == nil {
				t.Fatal("expected validation error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

// catalogVersionRequired must bump to v6 exactly when provides are
// present — an older binary would silently drop the declarations.
func TestProvideConformance_CatalogVersion(t *testing.T) {
	base := testSpec("plain")
	if v := catalogVersionRequired([]ModuleSpec{base}); v >= 6 {
		t.Fatalf("plain spec requires catalog v%d, want < 6", v)
	}
	withProvides := testSpec("with-provides")
	withProvides.Provides = []ProvideSpec{
		{Type: ProvideMCPServer, Command: []string{"srv"}},
	}
	if v := catalogVersionRequired([]ModuleSpec{withProvides}); v != 6 {
		t.Fatalf("provides spec requires catalog v%d, want 6", v)
	}
}
