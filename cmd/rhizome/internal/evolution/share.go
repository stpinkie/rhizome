package evolution

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/skills"
)

// newShareCommand implements `rhizome evolution share <name>` (Track 156):
// an operator-reviewed evolved skill is re-scanned by the guard, its
// .evolution-origin.json marker is confirmed present (PackSkillDir carries
// it into the bundle automatically), and the name is added to the
// mesh.skill_share allowlist so trusted peers can pull it.
func newShareCommand() *cobra.Command {
	var sel workspaceSelection
	var allowSuspicious, asJSON bool
	cmd := &cobra.Command{
		Use:   "share <name>",
		Short: "Share an evolved skill with trusted mesh peers",
		Long: "Re-scans the skill with the guard, verifies its " +
			".evolution-origin.json provenance marker, and adds the name to " +
			"mesh.skill_share so trusted peers can `mesh skill pull` it. " +
			"Shared evolved skills remain operator-reviewed exports — the " +
			"mesh does not endorse them.",
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			w := cmd.OutOrStdout()
			name := strings.TrimSpace(args[0])
			if err := skills.ValidateSkillName(name); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			cfg, err := loadEvolutionConfig()
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}

			dir, err := findSkillDir(cfg, sel, name)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}

			// Only evolution-marked skills share through this path — the
			// marker is what makes the export honest downstream.
			meta, err := skills.ReadEvolutionOrigin(dir)
			if err != nil {
				fmt.Fprintf(w, "error: %s has no %s marker — only evolved skills share via `evolution share`\n",
					name, skills.EvolutionOriginFile)
				return
			}

			scan := skills.ScanSkillDir(dir)
			if scan.Suspicious && !allowSuspicious {
				fmt.Fprintf(w, "error: guard flagged %s as suspicious; pass --allow-suspicious to share anyway:\n", name)
				for _, m := range scan.Matches {
					fmt.Fprintf(w, "  - %s\n", m)
				}
				return
			}

			added, err := addSkillShare(cfg, name)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}

			if asJSON {
				out := map[string]any{
					"skill":        name,
					"dir":          dir,
					"draft_id":     meta.DraftID,
					"added_to_share": added,
					"suspicious":   scan.Suspicious,
				}
				data, _ := json.MarshalIndent(out, "", "  ")
				fmt.Fprintln(w, string(data))
				return
			}
			if added {
				fmt.Fprintf(w, "Shared evolved skill %q (draft %s) — added to mesh.skill_share\n", name, meta.DraftID)
			} else {
				fmt.Fprintf(w, "Skill %q already in mesh.skill_share\n", name)
			}
			fmt.Fprintln(w, "Trusted peers can now `rhizome mesh skill pull` it; the bundle carries .evolution-origin.json provenance.")
			fmt.Fprintln(w, "A running daemon picks up the allowlist on restart.")
		},
	}
	sel.register(cmd)
	cmd.Flags().BoolVar(&allowSuspicious, "allow-suspicious", false, "share even if the guard scan flags the skill")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
	return cmd
}

// findSkillDir locates <name> under a workspace skills dir or the global
// skills root, requiring exactly one match.
func findSkillDir(cfg *config.Config, sel workspaceSelection, name string) (string, error) {
	var found string
	for _, ws := range skillSearchRoots(cfg, sel) {
		dir := filepath.Join(ws, "skills", name)
		if st, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil && !st.IsDir() {
			if found != "" && found != dir {
				return "", fmt.Errorf("skill %q exists in multiple locations; pass --workspace", name)
			}
			found = dir
		}
	}
	if found == "" {
		return "", fmt.Errorf("skill %q not found under any workspace or global skills dir", name)
	}
	return found, nil
}

// skillSearchRoots returns workspace paths to search plus the global skills
// root's parent (~/.rhizome, whose skills/ subdir holds global installs).
func skillSearchRoots(cfg *config.Config, sel workspaceSelection) []string {
	roots := make([]string, 0, 4)
	if sel.workspace != "" || sel.agent != "" {
		if list, err := sel.workspaces(cfg); err == nil {
			roots = append(roots, list...)
		}
	} else {
		roots = append(roots, cfg.WorkspacePath())
	}
	if home := internal.GetRhizomeHome(); home != "" {
		roots = append(roots, home)
	}
	return roots
}

// addSkillShare appends name to cfg.Mesh.SkillShare and persists the config.
// Returns false when the name was already listed.
func addSkillShare(cfg *config.Config, name string) (bool, error) {
	for _, s := range cfg.Mesh.SkillShare {
		if strings.TrimSpace(s) == name {
			return false, nil
		}
	}
	cfg.Mesh.SkillShare = append(cfg.Mesh.SkillShare, name)
	if err := config.SaveConfig(internal.GetConfigPath(), cfg); err != nil {
		return false, fmt.Errorf("save config: %w", err)
	}
	return true, nil
}
