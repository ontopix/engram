package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/remoteselect"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/syncgrant"
)

type target struct {
	Remote      string `json:"remote"`
	Ref         string `json:"remote_ref"`
	Destination string `json:"destination_id"`
}

type observation struct {
	Commit string    `json:"read_commit"`
	At     time.Time `json:"observed_at"`
}

type binding struct {
	target
	Stream  string `json:"stream"`
	Store   string `json:"physical_store"`
	Branch  string `json:"local_branch"`
	Routine string `json:"routine"`
	Tree    string `json:"tree_sha256"`
	State   string `json:"state,omitempty"`
}

type evidence struct {
	binding
	observation
	identity syncgrant.Binding
	store    *managedread.Store
	export   *checker.Snapshot
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func fingerprint(value any) string {
	// The controller only fingerprints closed, JSON-encodable value types.
	b, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return digest(b)
}

func validHash(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && strings.ToLower(s) == s
}

// Frame both fields. Opaque support files can contain any delimiter.
func routineDigest(tree *snapshot.Tree, directory string) string {
	prefix := directory + "/"
	var names []string
	for path := range tree.Files {
		if strings.HasPrefix(path, prefix) {
			names = append(names, path)
		}
	}
	slices.Sort(names)
	hash := sha256.New()
	for _, path := range names {
		for _, field := range [][]byte{[]byte(path[len(prefix):]), tree.Files[path].Data} {
			binary.Write(hash, binary.BigEndian, uint64(len(field)))
			hash.Write(field)
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (b binding) stateKey() string {
	// Streams without named state still have host receipts.
	if b.State == "" {
		return ""
	}
	return fingerprint([]string{b.Store, b.State})
}

func clean(result checker.Result) bool {
	return result.Status == checker.StatusComplete && !result.HasErrors()
}

func fresh(at, now time.Time) bool {
	return !at.After(now) && now.Sub(at) <= 5*time.Minute
}

func verify(ctx context.Context, r request, now time.Time) (*evidence, error) {
	branch, ok := strings.CutPrefix(r.Ref, "refs/heads/")
	if !ok || !remoteselect.ValidBranch(branch) || r.Remote == "" || strings.HasPrefix(r.Remote, "-") ||
		strings.ContainsAny(r.Remote, "\r\n\x00") || strings.TrimSpace(r.Destination) == "" ||
		strings.TrimSpace(r.machine) == "" || strings.TrimSpace(r.stream) == "" {
		return nil, errors.New("expected a machine, stable stream, remote, destination identity and full branch ref")
	}
	at, err := time.Parse(time.RFC3339Nano, r.observedAt)
	if err != nil || !fresh(at, now) {
		return nil, errors.New("need a fresh verification timestamp within the last five minutes")
	}
	store, err := managedread.Open(ctx, r.checkout)
	if err != nil {
		return nil, err
	}
	repo := store.Repository()
	if repo.Head == nil || repo.HeadRef != r.localRef {
		return nil, errors.New("checkout and observed local branch must match")
	}
	if err := pullflow.RequireIdle(repo); err != nil {
		return nil, err
	}
	oid, err := gitraw.ParseOID(repo.Format, r.commit)
	if err != nil || r.observedTip != r.commit || strings.Trim(r.commit, "0") == "" {
		return nil, errors.New("export must be pinned to the exact observed remote tip")
	}
	identity, err := syncgrant.Identify(repo)
	if err != nil {
		return nil, err
	}
	export, err := realDir(r.snapshot)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{identity.Store.Path, repo.GitDir, identity.GitDir.Path} {
		if overlap(p, export) || overlap(p, r.host) {
			return nil, errors.New("checkout, Git administration, export and host state must be separate")
		}
	}
	if overlap(export, r.host) {
		return nil, errors.New("host state overlaps export")
	}
	if _, err := os.Lstat(filepath.Join(export, ".git")); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("expected a standalone immutable export")
	}
	checked, err := checker.CheckFS(export)
	if err != nil {
		return nil, err
	}
	if !clean(checked.Validation) {
		return nil, errors.New("export validation failed or was incomplete")
	}
	if err := compareExport(ctx, repo, oid, checked.Tree); err != nil {
		return nil, err
	}
	for _, routine := range checked.Routines {
		if !routine.Listable || routine.Path != r.routine {
			continue
		}
		b := binding{target: r.target, Stream: r.stream, Branch: repo.HeadRef, Routine: routine.Path,
			Store: physical(r.machine, identity),
			Tree:  routineDigest(checked.Tree, routine.Path)}
		if routine.State != nil {
			b.State = *routine.State
		}
		return &evidence{b, observation{oid.String(), at.UTC()}, identity, store, checked}, nil
	}
	return nil, errors.New("no valid v2 routine at the exact logical directory")
}

func physical(machine string, id syncgrant.Binding) string {
	return fingerprint([]string{machine, id.Store.Path, id.Store.FileID, id.GitDir.Path, id.GitDir.FileID, id.Checkout})
}

func destinationID(d syncgrant.Destination) string {
	return digest([]byte("engram-shared-v1\x00" + d.URL + "\x00" + d.RemoteRef))
}

// Resolve both URLs again, under the host lock. A stale grant, split
// destination, missing checkout nonce or concurrent change cannot redirect work.
func (e *evidence) recheck(ctx context.Context, r request) error {
	store, err := managedread.Open(ctx, r.checkout)
	if err != nil {
		return err
	}
	repo := store.Repository()
	id, err := syncgrant.Identify(repo)
	if err != nil {
		return err
	}
	if id != e.identity || repo.Head == nil || *repo.Head != *e.store.Repository().Head {
		return errors.New("checkout changed during verification")
	}
	if err := pullflow.RequireIdle(repo); err != nil {
		return err
	}
	d, err := clonesync.ResolveDestination(ctx, store, r.Remote, strings.TrimPrefix(r.Ref, "refs/heads/"))
	if err != nil || d.Remote != r.Remote || d.RemoteRef != r.Ref || destinationID(d) != r.Destination {
		return errors.New("unverified, changed or split synchronization destination")
	}
	return nil
}

// Only an explicit operator approval may allocate a checkout nonce. The
// preview can predate that nonce, so report the final binding after approval.
func (e *evidence) establish(machine string) error {
	id, err := syncgrant.Establish(e.store.Repository())
	if err != nil {
		return err
	}
	expected := e.identity
	if expected.Checkout == "" {
		expected.Checkout = id.Checkout
	}
	if id != expected || id.Checkout == "" {
		return errors.New("checkout changed during authorization")
	}
	e.identity = id
	e.Store = physical(machine, id)
	return nil
}

// Check every logical file of the export against the required local object.
func compareExport(ctx context.Context, repo *gitraw.Repository, id gitraw.OID, export *snapshot.Tree) error {
	source, commit, err := repo.SnapshotSource(ctx, id)
	if err != nil {
		return err
	}
	expected, err := snapshot.Load(source)
	if err != nil {
		return err
	}
	if len(commit.Parents) > 1 || len(expected.Issues) > 0 || len(expected.Files) != len(export.Files) {
		return errors.New("export disagrees with pinned commit")
	}
	for path, file := range expected.Files {
		other, ok := export.Files[path]
		if !ok || !bytes.Equal(file.Data, other.Data) {
			return errors.New("export bytes disagree with pinned commit")
		}
	}
	return nil
}

func (e *evidence) accepted(ctx context.Context, op *operation) (string, error) {
	repo := e.store.Repository()
	_, commit, err := repo.SnapshotSource(ctx, *repo.Head)
	if err != nil {
		return "", err
	}
	if len(commit.Parents) != 1 || commit.Parents[0].String() != op.Base.Commit {
		return "", errors.New("expected one accepted change from the recorded base, inspect acceptance and recovery")
	}
	checked, err := e.store.InspectAcceptedState(ctx)
	if err != nil {
		return "", err
	}
	if !clean(checked.Validation) || checked.Snapshot == nil || !op.matches(checked.Snapshot) ||
		routineDigest(checked.Snapshot.Tree, e.Routine) != e.Tree {
		return "", errors.New("accepted state does not prove the intended record and authorized routine")
	}
	current, err := gitraw.Discover(ctx, repo.Root)
	if err != nil {
		return "", err
	}
	if current.Head == nil || *current.Head != *repo.Head || current.HeadRef != repo.HeadRef {
		return "", errors.New("accepted ref changed during verification")
	}
	return repo.Head.String(), pullflow.RequireIdle(current)
}
