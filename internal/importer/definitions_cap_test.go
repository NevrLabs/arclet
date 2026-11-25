package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestReadSkillDirectoryNames(t *testing.T) {
	const capNames = 64
	for _, tc := range []struct {
		name     string
		leaf     string
		sidecars int
		want     error
	}{
		{"one_over_cap", "SKILL.md", capNames, definitionLimit},
		{"over_cap_in_sidecars_alone", "SKILL.md", capNames + 1, definitionLimit},
		{"at_cap", "SKILL.md", capNames - 1, nil},
		{"case_alias", "skill.md", 0, definitionPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			skill := filepath.Join(root, "demo")
			if err := os.Mkdir(skill, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skill, tc.leaf), []byte("# Demo\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for i := range tc.sidecars {
				if err := os.WriteFile(filepath.Join(skill, fmt.Sprintf("sidecar-%d", i)), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			dir, err := os.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			var s DefinitionsSnapshot
			if err := s.readSkill(t.Context(), dir, "00000000-0000-4000-8000-000000000001", "demo"); err != tc.want {
				t.Fatalf("readSkill with %d names: got %v, want %v", tc.sidecars+1, err, tc.want)
			}
			if tc.want == nil && len(s.Candidates) != 1 {
				t.Fatalf("got %d candidates, want 1", len(s.Candidates))
			}
		})
	}
}
