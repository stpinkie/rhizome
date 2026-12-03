// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentrpc"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
	"github.com/stpinkie/rhizome/pkg/rhizome/testutil"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
)

// A3 inference mesh: a "GPU serving" node is just a mesh peer whose agent
// runner proxies to a local model server (llama.cpp exposes an
// OpenAI-compatible HTTP API). This test composes the full hop —
// requester → libp2p mesh → serving node → stub llama.cpp endpoint —
// and asserts the answer and the usage report both come back.

// stubLlamaCpp mimics llama-server's /v1/chat/completions endpoint.
func stubLlamaCpp(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		lastUser := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				lastUser = m.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-stub",
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": "served by " + req.Model + ": " + lastUser,
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     17,
				"completion_tokens": 9,
				"total_tokens":      26,
			},
		})
	}))
}

// llamaRunFunc is the serving node's runner: it forwards the delegated
// prompt to the local model endpoint and maps the response + usage onto
// the mesh result types — the same shape a llama.cpp module's agent
// loop produces.
func llamaRunFunc(
	endpoint, model string,
) func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
	return func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
		body, err := json.Marshal(map[string]any{
			"model": model,
			"messages": []map[string]string{
				{"role": "system", "content": req.SystemPrompt},
				{"role": "user", "content": req.SystemPrompt},
			},
			"max_tokens": 64,
		})
		if err != nil {
			return nil, nil, err
		}
		httpReq, err := http.NewRequestWithContext(
			ctx, http.MethodPost, endpoint+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, nil, errLlamaStatus(resp.StatusCode)
		}
		var chat struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&chat); err != nil {
			return nil, nil, err
		}
		if len(chat.Choices) == 0 {
			return nil, nil, errEmptyCompletion
		}
		usage := &toolshared.RemoteUsage{
			LLMCalls:         1,
			PromptTokens:     chat.Usage.PromptTokens,
			CompletionTokens: chat.Usage.CompletionTokens,
			TotalTokens:      chat.Usage.TotalTokens,
			DurationMS:       0,
		}
		return toolshared.NewToolResult(chat.Choices[0].Message.Content), usage, nil
	}
}

type meshTestError string

func (e meshTestError) Error() string { return string(e) }

const (
	errEmptyCompletion meshTestError = "empty completion"
)

func errLlamaStatus(code int) error {
	return meshTestError("llama endpoint status " + http.StatusText(code))
}

// TestMeshHopInferenceServing composes requester → mesh → serving node →
// stub llama.cpp endpoint and asserts result + usage cross the hop.
func TestMeshHopInferenceServing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	llama := stubLlamaCpp(t)
	defer llama.Close()

	idA := testutil.NewIdentity(t)
	idB := testutil.NewIdentity(t)

	nodeA, err := network.NewNode(ctx, idA.Libp2pPrivKey, network.Config{
		ListenAddrs:       []string{"/ip4/127.0.0.1/tcp/0"},
		DisableNATPortMap: true,
		DisableMDNS:       true,
	})
	require.NoError(t, err)
	defer func() { _ = nodeA.Close() }()

	addrsA := nodeA.BootstrapAddrs()
	require.NotEmpty(t, addrsA)

	nodeB, err := network.NewNode(ctx, idB.Libp2pPrivKey, network.Config{
		ListenAddrs:       []string{"/ip4/127.0.0.1/tcp/0"},
		BootstrapPeers:    []string{addrsA[0]},
		DisableNATPortMap: true,
		DisableMDNS:       true,
	})
	require.NoError(t, err)
	defer func() { _ = nodeB.Close() }()

	require.Eventually(t, func() bool {
		return network.IsConnectednessUp(nodeA.Connectedness(nodeB.ID()))
	}, 10*time.Second, 50*time.Millisecond, "nodeB should connect to nodeA")

	cfg := config.MeshConfig{
		Enabled:             true,
		AllowRemoteDelegate: true,
		AllowRemoteSpawn:    true,
		RemoteTimeout:       30 * time.Second,
	}

	meshA := NewMesh(nodeA, nil, idA, cfg, nil)
	require.NoError(t, meshA.Start(ctx))
	defer func() { _ = meshA.Stop() }()

	// NodeB is the "GPU" — its runner proxies to the stub llama.cpp.
	meshB := NewMesh(nodeB, nil, idB, cfg,
		llamaRunFunc(llama.URL, "llama3-stub-8b"))
	require.NoError(t, meshB.Start(ctx))
	defer func() { _ = meshB.Stop() }()

	meshA.TrustPeer(nodeB.ID())
	meshB.TrustPeer(nodeA.ID())

	// Wait for nodeB's manifest (periodic advert) so want_usage is sent.
	require.Eventually(t, func() bool {
		peerCap, ok := meshA.PeerCapabilities(nodeB.ID())
		return ok && peerCap.Allows["usage_report"]
	}, 10*time.Second, 100*time.Millisecond, "usage_report capability not discovered")

	var usage toolshared.RemoteUsage
	result, err := meshA.CallRemote(ctx, nodeB.ID(), RemoteCall{
		TargetAgentID: "inference",
		Model:         "llama3-stub-8b",
		SystemPrompt:  "Say hello",
		Async:         true,
		UsageSink:     &usage,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Contains(t, result.ForLLM, "served by llama3-stub-8b")
	assert.Equal(t, 17, usage.PromptTokens)
	assert.Equal(t, 9, usage.CompletionTokens)
	assert.Equal(t, 26, usage.TotalTokens)
	assert.Equal(t, 1, usage.LLMCalls)
}
