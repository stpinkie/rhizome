package network

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentmanifest"
)

// manifestItem mirrors the daemon's GET /network/manifests response item.
type manifestItem struct {
	agentmanifest.Manifest
	State string `json:"state"`
	Local bool   `json:"local,omitempty"`
}

// parseAgentPeer splits "agent@peer" into its parts. A bare agent id
// resolves with an empty peer (local manifests carry the node's own peer
// id, so the daemon matches either way).
func parseAgentPeer(s string) (agentID, peerID string) {
	if i := strings.Index(s, "@"); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

func manifestDaemonGet(path string) ([]byte, int, error) {
	return internal.DaemonRequest(http.MethodGet, path, nil, 15*time.Second)
}

func manifestDaemonPost(path string, payload any) ([]byte, int, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	return internal.DaemonRequest(http.MethodPost, path, data, 30*time.Second)
}

func fetchManifests(w *cobra.Command, query url.Values) []manifestItem {
	path := "/network/manifests"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	body, status, err := manifestDaemonGet(path)
	if err != nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v (daemon required)\n", err)
		os.Exit(1)
	}
	if status != http.StatusOK {
		fmt.Fprintf(w.OutOrStdout(), "daemon returned %d: %s\n", status, string(body))
		os.Exit(1)
	}
	var resp struct {
		Manifests []manifestItem `json:"manifests"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v\n", err)
		os.Exit(1)
	}
	return resp.Manifests
}

func formatClaims(claims map[string]string) string {
	if len(claims) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(claims))
	for k := range claims {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+claims[k])
	}
	return strings.Join(parts, " ")
}

func formatExpiry(m agentmanifest.Manifest) string {
	if m.ExpiresAt == nil {
		return "-"
	}
	return m.ExpiresAt.Local().Format("2006-01-02 15:04")
}

// NewManifestCommand returns the mesh manifest verb tree (daemon required).
func NewManifestCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "manifest",
		Short: "Inspect and revoke agent identity manifests (daemon required)",
	}
	cmd.AddCommand(
		newManifestListCommand(),
		newManifestShowCommand(),
		newManifestVerifyCommand(),
		newManifestRevokeCommand(),
	)
	return cmd
}

func newManifestListCommand() *cobra.Command {
	var peerFilter, stateFilter string
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List local and received agent manifests",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			w := cmd.OutOrStdout()
			vals := url.Values{}
			if peerFilter != "" {
				vals.Set("peer", peerFilter)
			}
			if stateFilter != "" {
				vals.Set("state", stateFilter)
			}
			items := fetchManifests(cmd, vals)
			if asJSON {
				data, _ := json.MarshalIndent(items, "", "  ")
				fmt.Fprintln(w, string(data))
				return
			}
			if len(items) == 0 {
				fmt.Fprintln(w, "No manifests.")
				return
			}
			fmt.Fprintf(w, "%-6s %-28s %-4s %-8s %-16s %s\n",
				"SCOPE", "AGENT", "REV", "STATE", "EXPIRES", "CLAIMS")
			for _, it := range items {
				scope := "remote"
				if it.Local {
					scope = "local"
				}
				fmt.Fprintf(w, "%-6s %-28s %-4d %-8s %-16s %s\n",
					scope, it.AgentID+"@"+shortPeer(it.PeerID), it.Revision,
					it.State, formatExpiry(it.Manifest), formatClaims(it.Claims))
			}
		},
	}
	cmd.Flags().StringVar(&peerFilter, "peer", "", "Only manifests issued by this peer id")
	cmd.Flags().StringVar(&stateFilter, "state", "", "Filter by state: live|expired|revoked")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print manifests as JSON")
	return cmd
}

func newManifestShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <agent>[@<peer>]",
		Short: "Show one agent manifest (bare agent resolves local)",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			agentID, peerID := parseAgentPeer(args[0])
			vals := url.Values{"agent": {agentID}}
			if peerID != "" {
				vals.Set("peer", peerID)
			}
			items := fetchManifests(cmd, vals)
			if len(items) == 0 {
				fmt.Fprintf(w, "No manifest for %s.\n", args[0])
				return
			}
			it := items[0]
			data, _ := json.MarshalIndent(it.Manifest, "", "  ")
			fmt.Fprintf(w, "state: %s\npeer:  %s\nlocal: %v\n\n%s\n",
				it.State, it.PeerID, it.Local, string(data))
		},
	}
}

func newManifestVerifyCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "verify <agent>[@<peer>] | <file>",
		Short: "Verify a manifest's signature and lifecycle state",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			arg := args[0]
			var payload map[string]any
			if strings.HasSuffix(arg, ".json") {
				payload = map[string]any{"path": arg}
			} else {
				agentID, peerID := parseAgentPeer(arg)
				payload = map[string]any{"agent_id": agentID}
				if peerID != "" {
					payload["peer_id"] = peerID
				}
			}
			body, status, err := manifestDaemonPost("/network/manifests/verify", payload)
			if err != nil {
				fmt.Fprintf(w, "error: %v (daemon required)\n", err)
				return
			}
			var resp struct {
				Found       bool   `json:"found"`
				Valid       bool   `json:"valid"`
				Error       string `json:"error"`
				State       string `json:"state"`
				Local       bool   `json:"local"`
				Fingerprint string `json:"fingerprint"`
				Revision    uint64 `json:"revision"`
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if !resp.Found {
				fmt.Fprintln(w, "Manifest not found.")
				return
			}
			verdict := "VALID"
			if !resp.Valid {
				verdict = "INVALID"
			}
			fmt.Fprintf(w, "%s  state=%s rev=%d\n", verdict, resp.State, resp.Revision)
			fmt.Fprintf(w, "fingerprint: %s\n", resp.Fingerprint)
			if resp.Error != "" {
				fmt.Fprintf(w, "note: %s\n", resp.Error)
			}
		},
	}
}

func newManifestRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <agent>",
		Short: "Revoke an agent manifest (writes a signed tombstone, daemon required)",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			body, status, err := manifestDaemonPost(
				"/network/manifests/revoke", map[string]any{"agent_id": args[0]})
			if err != nil {
				fmt.Fprintf(w, "error: %v (daemon required)\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			var resp struct {
				Revocation agentmanifest.Revocation `json:"revocation"`
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			fmt.Fprintf(w, "Revoked %s@%s at revision %d (tombstone %s)\n",
				resp.Revocation.AgentID, resp.Revocation.PeerID,
				resp.Revocation.Revision, resp.Revocation.RevokedAt.Local().Format(time.RFC3339))
		},
	}
}
