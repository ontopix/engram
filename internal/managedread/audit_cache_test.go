package managedread

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestAuditAcceptedRechecksHistoricalObjects(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nA later revision.\n")
	commitAll(t, root, "advance")
	store := openStore(t, root)
	first, err := store.AuditAccepted(t.Context())
	if err != nil || len(first.Audits) != 2 || first.Validation.HasErrors() {
		t.Fatalf("initial audit = %#v, %v", first, err)
	}
	for _, rev := range []string{"HEAD^", "HEAD~1^{tree}", "HEAD^:topics", "HEAD^:topics/why-files.md"} {
		t.Run(rev, func(t *testing.T) {
			oid := strings.TrimSpace(runGit(t, root, nil, "rev-parse", rev))
			path := filepath.Join(root, ".git", "objects", oid[:2], oid[2:])
			if err := os.Rename(path, path+".held"); err != nil {
				t.Fatal(err)
			}
			state, err := store.CheckAcceptedState(t.Context())
			if err != nil || state.Status != checker.StatusComplete || state.HasErrors() {
				t.Errorf("bounded current state = %#v, %v", state, err)
			}
			for _, handle := range []*Store{store, openStore(t, root)} {
				got, err := handle.AuditAccepted(t.Context())
				var raw *gitraw.Error
				if got != nil || !errors.Is(err, gitraw.ErrMissingObject) || !errors.As(err, &raw) || raw.OID.String() != oid {
					t.Errorf("missing %s: got audit=%t, err=%v", oid, got != nil, err)
				}
			}
			if err := os.Rename(path+".held", path); err != nil {
				t.Fatal(err)
			}
			for _, handle := range []*Store{store, openStore(t, root)} {
				got, err := handle.AuditAccepted(t.Context())
				if err != nil || got.Tip != first.Tip || !reflect.DeepEqual(got.Validation, first.Validation) || !reflect.DeepEqual(got.Audits, first.Audits) {
					t.Fatalf("restored %s: %#v, %v", oid, got, err)
				}
			}
		})
	}
}

func TestAuditAcceptedIndependentCalls(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	store := openStore(t, root)
	first, err := store.AuditAccepted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const name = "topics/why-files.md"
	original := string(first.Snapshots[first.Tip].Records[name].Bytes)
	first.Snapshots[first.Tip].Records[name].Bytes[0] ^= 0xff
	first.Raw.Commits = nil
	first.Audits = nil
	first.Validation.Findings = []checker.Finding{{Code: "E999", Path: "."}}

	runGit(t, root, nil, "config", "core.autocrlf", "true")
	second, err := store.AuditAccepted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second.Tip != first.Tip || len(second.Raw.Commits) != 1 || len(second.Audits) != 1 ||
		string(second.Snapshots[second.Tip].Records[name].Bytes) != original ||
		len(second.Validation.Findings) != 1 || !hasFinding(second.Validation.Findings, "E601", ".") {
		t.Fatalf("same-tip audit = %#v", second)
	}
}

func TestAcceptedAuditRuleSetIdentityMatchesNormativeSources(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{filepath.Join("..", "..", "docs", "spec", "README.md"), acceptedAuditCoreSHA256},
		{filepath.Join("..", "..", "docs", "spec", "annex-git.md"), acceptedAuditGitSHA256},
		{filepath.Join("..", "..", "docs", "spec", "annex-routines.md"), acceptedAuditRoutinesSHA256},
	}
	for _, test := range tests {
		data, err := os.ReadFile(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != test.want {
			t.Errorf("digest of %s = %s, want %s", test.path, got, test.want)
		}
	}
	wantIdentity := "core/v1@" + acceptedAuditCoreRevision + "@sha256:" + acceptedAuditCoreSHA256 +
		";annex-git/v1@" + acceptedAuditGitRevision + "@sha256:" + acceptedAuditGitSHA256 +
		";annex-routines/v2@" + acceptedAuditRoutinesRevision + "@sha256:" + acceptedAuditRoutinesSHA256
	if acceptedAuditRuleSetIdentity != wantIdentity {
		t.Fatalf("accepted audit rule-set identity = %q, want %q", acceptedAuditRuleSetIdentity, wantIdentity)
	}
}
