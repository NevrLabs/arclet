package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportedSkillNameClassification(t *testing.T) {
	longName := strings.Repeat("a", 65)
	for _, tc := range []struct {
		label, name, kind string
		want              error
		skipped           int
	}{
		{"invalid character skips even a symlink", longName + ".", "symlink", nil, 1},
		{"overlong symlink refuses as a path", longName, "symlink", definitionPath, 0},
		{"overlong file skips", longName, "file", nil, 1},
		{"overlong directory refuses as a limit", longName, "dir", definitionLimit, 0},
	} {
		t.Run(tc.label, func(t *testing.T) {
			root := t.TempDir()
			skills := filepath.Join(root, "skills")
			if err := os.Mkdir(skills, 0o700); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(skills, tc.name)
			var err error
			switch tc.kind {
			case "symlink":
				err = os.Symlink("missing", p)
			case "file":
				err = os.WriteFile(p, nil, 0o600)
			case "dir":
				err = os.Mkdir(p, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			dir, err := os.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			var s DefinitionsSnapshot
			err = s.readSkills(t.Context(), dir, "00000000-0000-4000-8000-000000000001")
			if err != tc.want || s.Skipped != tc.skipped || len(s.Candidates) != 0 {
				t.Fatalf("got error=%v skipped=%d candidates=%d; want error=%v skipped=%d candidates=0", err, s.Skipped, len(s.Candidates), tc.want, tc.skipped)
			}
		})
	}
}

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
