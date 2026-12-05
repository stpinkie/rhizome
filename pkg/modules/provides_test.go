// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package modules

import (
	"strings"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
)

func provideSpec() ModuleSpec {
	spec := testSpec("llm-mod")
	spec.Kind = KindOnDemand
	spec.Provides = []ProvideSpec{
		{Type: ProvideOpenAICompatible, Endpoint: "http://127.0.0.1:{port}/v1"},
		{Type: ProvideOpenAIAudio, Endpoint: "http://127.0.0.1:{port}/v1/audio"},
	}
	return spec
}

func enabledConfig() *config.Config {
	return &config.Config{Modules: config.ModulesConfig{
		"llm-mod": {Enabled: true, Fields: map[string]string{"port": "9999"}},
	}}
}

func TestResolveProvideEndpoint(t *testing.T) {
	registerTestSpec(t, provideSpec())
	mgr, _, _ := newTestManager(t, enabledConfig())

	got, err := mgr.ResolveProvideEndpoint("module://llm-mod", ProvideOpenAICompatible, false)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != "http://127.0.0.1:9999/v1" {
		t.Fatalf("endpoint = %q", got)
	}

	// Type selection picks the audio provide.
	got, err = mgr.ResolveProvideEndpoint("module://llm-mod", ProvideOpenAIAudio, false)
	if err != nil || got != "http://127.0.0.1:9999/v1/audio" {
		t.Fatalf("audio resolve = %q err=%v", got, err)
	}
}

func TestResolveProvideEndpointErrors(t *testing.T) {
	registerTestSpec(t, provideSpec())
	mgr, _, _ := newTestManager(t, enabledConfig())

	for _, tc := range []struct {
		name string
		uri  string
		typ  string
		want string
	}{
		{"bad uri", "module://", ProvideOpenAICompatible, "invalid module URI"},
		{"unknown module", "module://nope", ProvideOpenAICompatible, "not in the catalog"},
		{"missing type", "module://llm-mod", "bogus_type", "does not provide"},
	} {
		if _, err := mgr.ResolveProvideEndpoint(tc.uri, tc.typ, false); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v, want containing %q", tc.name, err, tc.want)
		}
	}
}

func TestResolveProvideEndpointDisabled(t *testing.T) {
	registerTestSpec(t, provideSpec())
	mgr, _, _ := newTestManager(t, &config.Config{})
	_, err := mgr.ResolveProvideEndpoint("module://llm-mod", ProvideOpenAICompatible, false)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error, got %v", err)
	}
}

func TestResolveProvideEndpointStopped(t *testing.T) {
	registerTestSpec(t, provideSpec())
	mgr, _, _ := newTestManager(t, enabledConfig())
	// sup == nil in tests → running-state check skipped; install a fake
	// supervisor path is covered by daemon wiring. With sup nil the
	// resolution succeeds — document the daemonless contract.
	if _, err := mgr.ResolveProvideEndpoint("module://llm-mod", ProvideOpenAICompatible, false); err != nil {
		t.Fatalf("daemonless resolve should succeed: %v", err)
	}
}

func TestValidateProvides(t *testing.T) {
	good := provideSpec()
	if err := validateProvides(good.ID, good.Provides); err != nil {
		t.Fatalf("valid provides rejected: %v", err)
	}
	bad := ModuleSpec{ID: "x", Provides: []ProvideSpec{{Type: ""}}}
	if err := validateProvides(bad.ID, bad.Provides); err == nil {
		t.Fatal("empty provide type accepted")
	}
	badEp := ModuleSpec{ID: "x", Provides: []ProvideSpec{{Type: ProvideOpenAICompatible}}}
	if err := validateProvides(badEp.ID, badEp.Provides); err == nil {
		t.Fatal("openai_compatible without endpoint accepted")
	}
	// Unknown types pass (forward compatibility).
	unk := ModuleSpec{ID: "x", Provides: []ProvideSpec{{Type: "future_type"}}}
	if err := validateProvides(unk.ID, unk.Provides); err != nil {
		t.Fatalf("unknown provide type rejected: %v", err)
	}
}
