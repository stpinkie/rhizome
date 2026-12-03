package skills

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvolvedSkillNames(t *testing.T) {
	ws := t.TempDir()
	skillsRoot := filepath.Join(ws, "skills")

	// One evolved skill, one plain skill, one malformed marker.
	for _, name := range []string{"evolved-a", "plain", "evolved-b"} {
		dir := filepath.Join(skillsRoot, name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("x"), 0o644))
	}
	require.NoError(t, WriteEvolutionOrigin(filepath.Join(skillsRoot, "evolved-a"), EvolutionOriginMeta{
		OriginKind: EvolutionOriginKind, DraftID: "d1",
	}))
	require.NoError(t, WriteEvolutionOrigin(filepath.Join(skillsRoot, "evolved-b"), EvolutionOriginMeta{
		OriginKind: EvolutionOriginKind, DraftID: "d2",
	}))
	// Malformed marker must not count.
	require.NoError(t, os.WriteFile(
		filepath.Join(skillsRoot, "plain", EvolutionOriginFile), []byte("{"), 0o600))

	assert.Equal(t, []string{"evolved-a", "evolved-b"}, EvolvedSkillNames(ws))
	assert.Nil(t, EvolvedSkillNames(filepath.Join(t.TempDir(), "missing")))
}
