package evolution

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	rhevo "github.com/stpinkie/rhizome/pkg/evolution"
)

// newActivityCommand renders the persisted evolution audit trail —
// daemonless, straight off the state dirs.
func newActivityCommand() *cobra.Command {
	var sel workspaceSelection
	var tail int
	var kind string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "activity",
		Short: "Show the evolution audit trail (runs, drafts, applies, rollbacks)",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			w := cmd.OutOrStdout()
			cfg, err := loadEvolutionConfig()
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			workspaces, err := sel.workspaces(cfg)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			explicit := sel.workspace != "" || sel.agent != ""
			stateDir := ""
			if cfg != nil {
				stateDir = cfg.Evolution.StateDir
			}
			kind = strings.TrimPrefix(strings.TrimSpace(kind), "evolution.")

			seenRoots := make(map[string]struct{})
			entries := make([]rhevo.AuditEntry, 0, tail)
			for _, ws := range workspaces {
				root := rhevo.NewPaths(ws, stateDir).RootDir
				if _, ok := seenRoots[root]; ok {
					continue
				}
				seenRoots[root] = struct{}{}
				list, err := rhevo.LoadAuditTail(root, tail)
				if err != nil {
					fmt.Fprintf(w, "error: %v\n", err)
					return
				}
				for _, e := range list {
					if explicit && e.Workspace != "" && e.Workspace != ws {
						continue
					}
					if kind != "" && !strings.HasPrefix(e.Op, kind) {
						continue
					}
					entries = append(entries, e)
				}
			}
			rhevo.SortAuditEntries(entries)
			if len(entries) > tail {
				entries = entries[:tail]
			}

			if asJSON {
				data, _ := json.MarshalIndent(entries, "", "  ")
				fmt.Fprintln(w, string(data))
				return
			}
			if len(entries) == 0 {
				fmt.Fprintln(w, "No evolution activity recorded yet.")
				return
			}
			for _, e := range entries {
				fmt.Fprintf(w, "%s  %-22s  %s", e.Timestamp.Local().Format("2006-01-02 15:04:05"), e.Op, e.Workspace)
				if len(e.Attrs) > 0 {
					keys := make([]string, 0, len(e.Attrs))
					for k := range e.Attrs {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					parts := make([]string, 0, len(keys))
					for _, k := range keys {
						parts = append(parts, fmt.Sprintf("%s=%v", k, e.Attrs[k]))
					}
					fmt.Fprintf(w, "  %s", strings.Join(parts, " "))
				}
				fmt.Fprintln(w)
			}
		},
	}
	sel.register(cmd)
	cmd.Flags().IntVar(&tail, "tail", 50, "maximum entries to show (0 = all)")
	cmd.Flags().StringVar(&kind, "kind", "", "op prefix filter, e.g. run. or draft.accepted")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}
