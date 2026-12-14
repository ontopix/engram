package skills

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
)

func TestCanonicalSkillsOnlyBundleIsCompleteAndRuntimeNeutral(t *testing.T) {
	manifest, err := VerifiedManifest()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"engram-design", "engram-evolve", "engram-find", "engram-maintain", "engram-routine", "engram-run", "engram-write", "using-engram"}
	for index, entry := range manifest.Skills {
		if entry.Name != want[index] {
			t.Fatalf("skill %d = %#v", index, entry)
		}
		data, err := fs.ReadFile(FS(), entry.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(data, []byte("---\nname: "+entry.Name+"\ndescription: ")) || !bytes.Contains(data, []byte("core specification as the sole authority")) {
			t.Fatalf("skill %s lacks canonical frontmatter or authority boundary", entry.Name)
		}
		for _, forbidden := range []string{".claude/", ".agents/", ".codex/", "mcp__", "engram commit", "engram pull", "engram push"} {
			if strings.Contains(string(data), forbidden) {
				t.Errorf("skill %s contains runtime/CLI-specific binding %q", entry.Name, forbidden)
			}
		}
	}
}

func TestBundleContainsNoUnmanifestedExecutable(t *testing.T) {
	err := fs.WalkDir(FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || name == "manifest-v1.json" || strings.HasSuffix(name, "/SKILL.md") {
			return nil
		}
		t.Fatalf("unexpected skills-only payload %q", name)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSkillArtifactAndManifestRejectMalformedMetadata(t *testing.T) {
	valid := []byte("---\nname: example-skill\ndescription: Useful example.\n---\n\n# Example\n")
	if err := validateSkillArtifact(valid, "example-skill"); err != nil {
		t.Fatalf("valid skill rejected: %v", err)
	}
	for _, test := range []struct {
		name string
		data []byte
	}{
		{name: "directory mismatch", data: bytes.Replace(valid, []byte("example-skill"), []byte("other-skill"), 1)},
		{name: "duplicate YAML field", data: bytes.Replace(valid, []byte("description:"), []byte("name: duplicate\ndescription:"), 1)},
		{name: "unknown field", data: bytes.Replace(valid, []byte("description:"), []byte("license: MIT\ndescription:"), 1)},
		{name: "missing closing delimiter", data: bytes.Replace(valid, []byte("\n---\n"), []byte("\n"), 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateSkillArtifact(test.data, "example-skill"); err == nil {
				t.Fatal("malformed canonical skill accepted")
			}
		})
	}
	if err := rejectDuplicateJSONFields([]byte(`{"version":1,"version":1}`)); err == nil {
		t.Fatal("duplicate manifest field accepted")
	}
}

// Compare the shared safety steps, allowing each workflow to describe its
// own draft and structural companions. Each installed skill stands alone.
func TestCommonWriteBoundary(t *testing.T) {
	var reference []string
	for _, name := range []string{"write", "maintain", "evolve", "design", "routine"} {
		b, err := fs.ReadFile(FS(), "engram-"+name+"/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		_, body, ok := strings.Cut(string(b), "## Respect the managed-write boundary\n")
		if !ok {
			t.Fatalf("engram-%s lacks the managed-write reminder", name)
		}
		boundary, _, _ := strings.Cut(body, "\n## ")
		for _, required := range []string{"accepted state", "working draft", "entire index", "initial candidate", "final candidate", "recovery", "confirmed publication"} {
			if !strings.Contains(strings.Join(strings.Fields(boundary), " "), required) {
				t.Errorf("engram-%s lacks %q", name, required)
			}
		}
		for index, pair := range [][2]string{{"\n2. ", "\n3. "}, {"\n5. ", "\n7. "}} {
			_, start, found := strings.Cut(boundary, pair[0])
			step, _, end := strings.Cut(start, pair[1])
			if !found || !end {
				t.Fatalf("engram-%s lacks a common step at %q", name, pair[0])
			}
			if name == "write" {
				reference = append(reference, step)
			} else if step != reference[index] {
				t.Errorf("engram-%s diverges from engram-write at %q", name, pair[0])
			}
		}
	}
}
