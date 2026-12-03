package network

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
)

// NewSessionCommand exposes session-home administration through the
// daemon's /network/session-home endpoints (docs/design/lease-resume.md §14).
// All subcommands require the daemon.
func NewSessionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Inspect and manage session-home state (daemon required)",
	}
	cmd.AddCommand(
		newSessionListCommand(),
		newSessionShowCommand(),
		newSessionEventsCommand(),
		newSessionDeleteCommand(),
		newSessionMigrateCommand(),
		newSessionSnapshotCommand(),
	)
	return cmd
}

func daemonSessionRequest(method, path string, body any) ([]byte, int, error) {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
	}
	return internal.DaemonRequest(method, path, data, 30*time.Second)
}

func newSessionListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List sessions known to the session-home service",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			w := cmd.OutOrStdout()
			body, status, err := daemonSessionRequest(http.MethodGet, "/network/session-home", nil)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if asJSON {
				fmt.Fprintln(w, string(body))
				return
			}
			var resp struct {
				LocalPeer string `json:"local_peer"`
				Sessions  []struct {
					Session struct {
						AgentID    string `json:"agent_id"`
						SessionKey string `json:"session_key"`
					} `json:"session"`
					HomePeer  string `json:"home_peer"`
					Epoch     uint64 `json:"epoch"`
					Seq       uint64 `json:"seq"`
					IsHome    bool   `json:"is_home"`
					Health    string `json:"health,omitempty"`
					UpdatedAt string `json:"updated_at"`
				} `json:"sessions"`
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			fmt.Fprintf(w, "local peer: %s\n", resp.LocalPeer)
			if len(resp.Sessions) == 0 {
				fmt.Fprintln(w, "No session-home records.")
				return
			}
			for _, s := range resp.Sessions {
				where := "remote"
				if s.IsHome {
					where = "home"
				}
				line := fmt.Sprintf(
					"  %s:%s  home=%s (%s)  epoch=%d seq=%d",
					s.Session.AgentID,
					s.Session.SessionKey,
					shortPeer(s.HomePeer),
					where,
					s.Epoch,
					s.Seq,
				)
				if s.Health != "" {
					line += "  health=" + s.Health
				}
				fmt.Fprintln(w, line)
			}
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}

func newSessionShowCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <agent> <session-key>",
		Short: "Show the home record and replica state for one session",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			q := url.Values{}
			q.Set("agent", args[0])
			q.Set("key", args[1])
			body, status, err := daemonSessionRequest(
				http.MethodGet,
				"/network/session-home/session?"+q.Encode(),
				nil,
			)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if asJSON {
				fmt.Fprintln(w, string(body))
				return
			}
			var resp struct {
				Record struct {
					HomePeer     string   `json:"home_peer"`
					Epoch        uint64   `json:"epoch"`
					Seq          uint64   `json:"seq"`
					SnapshotHash string   `json:"snapshot_hash"`
					Replicas     []string `json:"replicas"`
					UpdatedAt    string   `json:"updated_at"`
				} `json:"record"`
				IsHome     bool   `json:"is_home"`
				Replica    bool   `json:"replica"`
				ReplicaSeq uint64 `json:"-"`
				Health     string `json:"health"`
			}
			// Replica state arrives nested; decode loosely for display.
			var raw map[string]any
			_ = json.Unmarshal(body, &raw)
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			fmt.Fprintf(w, "session %s:%s\n", args[0], args[1])
			fmt.Fprintf(
				w,
				"  home: %s (%s)\n",
				resp.Record.HomePeer,
				map[bool]string{true: "local", false: "remote"}[resp.IsHome],
			)
			fmt.Fprintf(w, "  epoch: %d  seq: %d\n", resp.Record.Epoch, resp.Record.Seq)
			if resp.Record.SnapshotHash != "" {
				fmt.Fprintf(w, "  snapshot: %s\n", resp.Record.SnapshotHash)
			}
			if rs, ok := raw["replica_state"].(map[string]any); ok {
				fmt.Fprintf(w, "  replica seq: %v (epoch %v)\n", rs["seq"], rs["epoch"])
			}
			if len(resp.Record.Replicas) > 0 {
				fmt.Fprintf(w, "  replicas: %v\n", resp.Record.Replicas)
			}
			if resp.Health != "" {
				fmt.Fprintf(w, "  health: %s\n", resp.Health)
			}
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}

func newSessionEventsCommand() *cobra.Command {
	var since uint64
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "events <agent> <session-key>",
		Short: "Show the replicated event tail for one session",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			q := url.Values{}
			q.Set("agent", args[0])
			q.Set("key", args[1])
			if since > 0 {
				q.Set("since", fmt.Sprintf("%d", since))
			}
			if limit > 0 {
				q.Set("limit", fmt.Sprintf("%d", limit))
			}
			body, status, err := daemonSessionRequest(
				http.MethodGet,
				"/network/session-home/events?"+q.Encode(),
				nil,
			)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if asJSON {
				fmt.Fprintln(w, string(body))
				return
			}
			var resp struct {
				Events []struct {
					Seq       uint64 `json:"seq"`
					Epoch     uint64 `json:"epoch"`
					Kind      string `json:"kind"`
					Author    string `json:"author"`
					CreatedAt string `json:"created_at"`
				} `json:"events"`
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			// Events nest op.kind; decode a second pass for display.
			var raw struct {
				Events []map[string]any `json:"events"`
			}
			_ = json.Unmarshal(body, &raw)
			for _, e := range raw.Events {
				kind, _ := e["kind"].(string)
				if kind == "" {
					if op, ok := e["op"].(map[string]any); ok {
						kind, _ = op["kind"].(string)
					}
				}
				fmt.Fprintf(w, "  seq=%v epoch=%v %s author=%v at=%v\n",
					e["seq"], e["epoch"], kind, e["author"], e["created_at"])
			}
			_ = resp
		},
	}
	cmd.Flags().Uint64Var(&since, "since", 0, "only events after this seq")
	cmd.Flags().IntVar(&limit, "limit", 0, "max events (daemon caps at 4096)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}

func newSessionDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <agent> <session-key>",
		Short: "Delete a session at its home and locally",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			body, status, err := daemonSessionRequest(
				http.MethodPost,
				"/network/session-home/session/delete",
				map[string]string{"agent": args[0], "key": args[1]},
			)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			fmt.Fprintf(w, "deleted session %s:%s\n", args[0], args[1])
		},
	}
}

func newSessionMigrateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate <agent> <session-key> <target-peer-id>",
		Short: "Move a session's pinned home to another trusted peer",
		Args:  cobra.ExactArgs(3),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			body, status, err := daemonSessionRequest(
				http.MethodPost,
				"/network/session-home/session/migrate",
				map[string]string{"agent": args[0], "key": args[1], "target": args[2]},
			)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			fmt.Fprintf(w, "migrated session %s:%s to %s\n", args[0], args[1], args[2])
		},
	}
}

func newSessionSnapshotCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "snapshot <agent> <session-key>",
		Short: "Force a fresh snapshot bundle at the session's home peer",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			body, status, err := daemonSessionRequest(
				http.MethodPost,
				"/network/session-home/session/snapshot",
				map[string]string{"agent": args[0], "key": args[1]},
			)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				return
			}
			if asJSON {
				fmt.Fprintln(w, string(body))
				return
			}
			var resp struct {
				Ref string `json:"snapshot_ref"`
			}
			if err := json.Unmarshal(body, &resp); err == nil && resp.Ref != "" {
				fmt.Fprintf(w, "snapshot: %s\n", resp.Ref)
				return
			}
			fmt.Fprintln(w, string(body))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}

func shortPeer(id string) string {
	if len(id) > 16 {
		return id[:8] + "…" + id[len(id)-4:]
	}
	return id
}
