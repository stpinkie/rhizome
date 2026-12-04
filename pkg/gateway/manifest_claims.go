package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"runtime"
	"strings"

	"github.com/stpinkie/rhizome/pkg/agent"
	"github.com/stpinkie/rhizome/pkg/config"
)

// manifestClaims builds the v1 claims map for an agent manifest from
// measured node/agent posture. Claims are issuer assertions describing
// configured reality — receivers verify the signature, not the truth;
// claim trust derives from peer trust.
//
// v1 reserved keys (see docs/specs/agent-manifest.md):
//   - tools:         comma-separated registered tool names (the agent's
//     live tool registry — what it can actually call, not a config wish)
//   - sandbox:       none | subprocess | sandbox-exec — the effective
//     isolation posture for child processes
//   - evolution:     off | observe | draft | apply — the configured
//     evolution mode
//   - policy_digest: sha256 over the node's dispatch policy inputs
//     (allow_remote_delegate, allow_remote_spawn, and the mesh.acl rule
//     list, canonicalized) — that a policy exists, not its contents
func manifestClaims(cfg *config.Config, inst *agent.AgentInstance) map[string]string {
	claims := map[string]string{
		"sandbox":       sandboxClaim(cfg.Isolation),
		"evolution":     evolutionClaim(cfg.Evolution),
		"policy_digest": meshPolicyDigest(cfg.Mesh),
	}
	if inst != nil && inst.Tools != nil {
		if names := inst.Tools.List(); len(names) > 0 {
			claims["tools"] = strings.Join(names, ",")
		}
	}
	return claims
}

// sandboxClaim collapses the isolation config into the v1 vocabulary.
// "auto"/"" resolve per-OS the same way the isolation backends do:
// sandbox-exec on darwin, subprocess isolation (bubblewrap/job object)
// elsewhere.
func sandboxClaim(iso config.IsolationConfig) string {
	backend := strings.ToLower(strings.TrimSpace(iso.Backend))
	if !iso.Enabled || backend == "none" {
		return "none"
	}
	if backend == "sandbox-exec" ||
		((backend == "" || backend == "auto") && runtime.GOOS == "darwin") {
		return "sandbox-exec"
	}
	return "subprocess"
}

func evolutionClaim(evo config.EvolutionConfig) string {
	if mode := evo.EffectiveMode(); mode != "" {
		return mode
	}
	return "off"
}

// meshPolicyDigest digests the tight input set that defines this node's
// remote-execution policy: the global allow flags plus the ACL rule list.
// The digest changes when dispatch authorization changes, giving peers a
// cheap "same policy?" comparison without leaking rule contents.
func meshPolicyDigest(mesh config.MeshConfig) string {
	input := struct {
		AllowDelegate bool                 `json:"allow_delegate"`
		AllowSpawn    bool                 `json:"allow_spawn"`
		ACL           []config.MeshACLRule `json:"acl"`
	}{
		AllowDelegate: mesh.AllowRemoteDelegate,
		AllowSpawn:    mesh.AllowRemoteSpawn,
		ACL:           mesh.ACL,
	}
	data, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:16])
}
