package network

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg/rhizome/attest"
)

// NewAttestCommand returns the mesh attest verb tree (daemon required).
func NewAttestCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "attest",
		Short: "Inspect and issue attestation receipts (daemon required)",
	}
	cmd.AddCommand(
		newAttestEndorseCommand(),
		newAttestListCommand(),
		newAttestShowCommand(),
		newAttestVerifyCommand(),
	)
	return cmd
}

func attestDaemonGet(path string) ([]byte, int, error) {
	return internal.DaemonRequest(http.MethodGet, path, nil, 15*time.Second)
}

func attestDaemonPost(path string, payload any) ([]byte, int, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	return internal.DaemonRequest(http.MethodPost, path, data, 30*time.Second)
}

func fetchAttestations(w *cobra.Command, query url.Values) []attest.Attestation {
	path := "/network/attest"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	body, status, err := attestDaemonGet(path)
	if err != nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v (daemon required)\n", err)
		os.Exit(1)
	}
	if status != http.StatusOK {
		fmt.Fprintf(w.OutOrStdout(), "daemon returned %d: %s\n", status, string(body))
		os.Exit(1)
	}
	var resp struct {
		Attestations []attest.Attestation `json:"attestations"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v\n", err)
		os.Exit(1)
	}
	return resp.Attestations
}

func fetchAttestation(w *cobra.Command, path string) *attest.Attestation {
	body, status, err := attestDaemonGet(path)
	if err != nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v (daemon required)\n", err)
		os.Exit(1)
	}
	if status != http.StatusOK {
		fmt.Fprintf(w.OutOrStdout(), "daemon returned %d: %s\n", status, string(body))
		os.Exit(1)
	}
	var resp struct {
		Attestation *attest.Attestation `json:"attestation"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Attestation == nil {
		fmt.Fprintf(w.OutOrStdout(), "error: %v\n", err)
		os.Exit(1)
	}
	return resp.Attestation
}

func newAttestEndorseCommand() *cobra.Command {
	var score, tasks int
	var note, ttl string

	cmd := &cobra.Command{
		Use:   "endorse <agent@peer|sha256:…>",
		Short: "Issue an endorsement attestation for a manifest fingerprint",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			payload := map[string]any{
				"score": score,
				"tasks": tasks,
				"note":  note,
			}
			if ttl != "" {
				payload["ttl"] = ttl
			}
			// sha256:… is a raw fingerprint subject; anything else (agent or
			// agent@peer) resolves via the daemon's agent/peer fields.
			if strings.HasPrefix(args[0], "sha256:") {
				payload["subject"] = args[0]
			} else {
				payload["agent"] = args[0]
			}
			body, status, err := attestDaemonPost("/network/attest/endorse", payload)
			if err != nil {
				fmt.Fprintf(w, "error: %v (daemon required)\n", err)
				os.Exit(1)
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				os.Exit(1)
			}
			var resp struct {
				Attestation *attest.Attestation `json:"attestation"`
			}
			if err := json.Unmarshal(body, &resp); err != nil || resp.Attestation == nil {
				fmt.Fprintf(w, "error: %v\n", err)
				os.Exit(1)
			}
			a := resp.Attestation
			fmt.Fprintf(w, "Attestation %s\n", a.ID)
			fmt.Fprintf(w, "  kind:    %s\n", a.Kind)
			fmt.Fprintf(w, "  subject: %s\n", a.Subject)
			fmt.Fprintf(w, "  issuer:  %s\n", a.IssuerPeer)
		},
	}
	cmd.Flags().IntVar(&score, "score", 0, "Endorsement score")
	cmd.Flags().IntVar(&tasks, "tasks", 0, "Tasks the endorsement covers")
	cmd.Flags().StringVar(&note, "note", "", "Free-text note recorded in the payload")
	cmd.Flags().StringVar(&ttl, "ttl", "", "Receipt lifetime (e.g. 720h); empty = non-expiring")
	return cmd
}

func newAttestListCommand() *cobra.Command {
	var subject, kind string
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List attestation receipts (newest first)",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			w := cmd.OutOrStdout()
			vals := url.Values{}
			if subject != "" {
				vals.Set("subject", subject)
			}
			if kind != "" {
				vals.Set("kind", kind)
			}
			items := fetchAttestations(cmd, vals)
			if asJSON {
				data, _ := json.MarshalIndent(items, "", "  ")
				fmt.Fprintln(w, string(data))
				return
			}
			if len(items) == 0 {
				fmt.Fprintln(w, "No attestations.")
				return
			}
			fmt.Fprintf(w, "%-20s %-12s %-70s %-20s %s\n",
				"ID", "KIND", "SUBJECT", "ISSUER", "ISSUED")
			for _, a := range items {
				fmt.Fprintf(w, "%-20s %-12s %-70s %-20s %s\n",
					shortAttestID(a.ID), a.Kind, a.Subject,
					shortPeer(a.IssuerPeer), a.IssuedAt.Local().Format("2006-01-02 15:04"))
			}
		},
	}
	cmd.Flags().StringVar(&subject, "subject", "", "Filter by subject fingerprint prefix")
	cmd.Flags().StringVar(&kind, "kind", "", "Filter by kind (endorsement|review)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print as JSON")
	return cmd
}

func newAttestShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show one attestation receipt",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			a := fetchAttestation(cmd, "/network/attest/show?id="+url.QueryEscape(args[0]))
			data, _ := json.MarshalIndent(a, "", "  ")
			fmt.Fprintln(w, string(data))
		},
	}
}

func newAttestVerifyCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "verify <id>",
		Short: "Verify an attestation receipt's signature",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			path := "/network/attest/verify?id=" + url.QueryEscape(args[0])
			body, status, err := attestDaemonGet(path)
			if err != nil {
				fmt.Fprintf(w, "error: %v (daemon required)\n", err)
				os.Exit(1)
			}
			if status != http.StatusOK {
				fmt.Fprintf(w, "daemon returned %d: %s\n", status, string(body))
				os.Exit(1)
			}
			var resp struct {
				Valid   bool   `json:"valid"`
				Issuer  string `json:"issuer"`
				Subject string `json:"subject"`
				Kind    string `json:"kind"`
				Expired bool   `json:"expired"`
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				os.Exit(1)
			}
			if resp.Valid {
				fmt.Fprintf(w, "valid: %s by %s on %s\n", resp.Kind, resp.Issuer, resp.Subject)
				return
			}
			fmt.Fprintf(w, "INVALID attestation %s (expired=%v)\n", args[0], resp.Expired)
			os.Exit(1)
		},
	}
}

func shortAttestID(id string) string {
	if len(id) > 20 {
		return id[:20] + "…"
	}
	return id
}
