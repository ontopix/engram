package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/draft"
)

func TestDraftCommandsJSONAndStandardInput(t *testing.T) {
	root := managedFixture(t)
	record := filepath.Join(root, "topics", "derived-state.md")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data,
		[]byte("description: \"Indexes and caches are rebuildable projections; the files stay the truth.\""),
		[]byte("description: \"Derived indexes remain disposable.\""), 1)
	if err := os.WriteFile(record, data, 0o644); err != nil {
		t.Fatal(err)
	}

	checked := runDraftJSON(t, root, nil, "fmt", "topics", "--check", "--format", "json")
	assertEnvelope(t, checked, "fmt", cli.OutcomeIssues, 1)
	checkResult := decodeObject(t, checked.Result)
	assertExactKeys(t, checkResult, "dry_run", "check", "changed", "paths")
	if checkResult["changed"] != true {
		t.Fatalf("fmt check = %#v", checkResult)
	}

	formatted := runDraftJSON(t, root, nil, "fmt", "topics", "--format", "json")
	assertEnvelope(t, formatted, "fmt", cli.OutcomeOK, 0)
	if decodeObject(t, formatted.Result)["changed"] != true {
		t.Fatal("fmt did not publish catalog update")
	}

	body := "# Standard input\n\nRemembered exactly.\n"
	created := runDraftJSON(t, root, strings.NewReader(body), "new", "note@v1", "topics/stdin.md",
		"--description", "A record read from standard input.", "--body", "-", "--format", "json")
	assertEnvelope(t, created, "new", cli.OutcomeOK, 0)
	newResult := decodeObject(t, created.Result)
	assertExactKeys(t, newResult, "dry_run", "changed", "record", "catalogs")
	if newResult["record"] != "topics/stdin.md" {
		t.Fatalf("new = %#v", newResult)
	}
	createdBytes, err := os.ReadFile(filepath.Join(root, "topics", "stdin.md"))
	if err != nil || !bytes.HasSuffix(createdBytes, []byte(body)) {
		t.Fatalf("created bytes: %v %q", err, createdBytes)
	}

	copied := runDraftJSON(t, root, nil, "schema", "copy", "person@v1", "--format", "json")
	assertEnvelope(t, copied, "schema.copy", cli.OutcomeOK, 0)
	copyResult := decodeObject(t, copied.Result)
	assertExactKeys(t, copyResult, "dry_run", "changed", "schema", "path")
	if copyResult["path"] != ".engram/schemas/person@v1.md" {
		t.Fatalf("copy = %#v", copyResult)
	}

	moved := runDraftJSON(t, root, nil, "mv", "topics/stdin.md", "topics/stdin-moved.md", "--format", "json")
	assertEnvelope(t, moved, "mv", cli.OutcomeOK, 0)
	moveResult := decodeObject(t, moved.Result)
	assertExactKeys(t, moveResult, "dry_run", "changed", "from", "to", "paths", "catalogs")
	if moveResult["from"] != "topics/stdin.md" || moveResult["to"] != "topics/stdin-moved.md" {
		t.Fatalf("mv = %#v", moveResult)
	}
	if _, err := os.Stat(filepath.Join(root, "topics", "stdin.md")); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
	if movedBytes, err := os.ReadFile(filepath.Join(root, "topics", "stdin-moved.md")); err != nil || !bytes.HasSuffix(movedBytes, []byte(body)) {
		t.Fatalf("moved bytes: %v %q", err, movedBytes)
	}
}

func TestDraftMutationFailureHasExactClosedJSON(t *testing.T) {
	result := draftFailure(&draft.Error{
		Kind: draft.ErrorConflict, Operation: "fmt", Err: errors.New("fault"),
		Mutation: &draft.Mutation{Durable: true, CheckoutChanged: true, RecoveryRequired: true},
	}, "format catalogs")
	if result.Outcome != cli.OutcomeError || result.Error == nil || result.Error.Kind != cli.ErrorConflict {
		t.Fatalf("result = %#v", result)
	}
	encoded, err := json.Marshal(result.Value)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"durable":true,"local_refs":[],"head":null,"checkout_changed":true,"remote":null,"recovery_required":true}`
	if string(encoded) != want {
		t.Fatalf("mutation JSON = %s, want %s", encoded, want)
	}
}

func TestDraftRendezvousReleaseReportsExactResidualState(t *testing.T) {
	injected := errors.New("injected release failure")
	for _, test := range []struct {
		name     string
		residual bool
	}{
		{name: "removed lock", residual: false},
		{name: "residual lock", residual: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := releaseDraftRendezvous(fakeDraftRendezvousHandle{mutated: true, recoveryRequired: test.residual, err: injected})
			mutation, present := draft.MutationOf(err)
			if !errors.Is(err, injected) || !present || !mutation.Durable || mutation.CheckoutChanged || mutation.RecoveryRequired != test.residual {
				t.Fatalf("error = %v, mutation = %#v, present = %t", err, mutation, present)
			}
			result := draftFailure(err, "format catalogs")
			closed, ok := result.Value.(cli.MutationResult)
			if !ok || !closed.Durable || closed.CheckoutChanged || closed.RecoveryRequired != test.residual {
				t.Fatalf("command result = %#v", result)
			}
		})
	}
	err := releaseDraftRendezvous(fakeDraftRendezvousHandle{mutated: true, recoveryRequired: true})
	mutation, present := draft.MutationOf(err)
	if err == nil || !present || !mutation.Durable || !mutation.RecoveryRequired {
		t.Fatalf("silent residual release error = %v, mutation = %#v, present = %t", err, mutation, present)
	}
}

type fakeDraftRendezvousHandle struct {
	mutated          bool
	recoveryRequired bool
	err              error
}

func (h fakeDraftRendezvousHandle) Release() error { return h.err }
func (h fakeDraftRendezvousHandle) Mutated() bool  { return h.mutated }
func (h fakeDraftRendezvousHandle) RecoveryRequired() bool {
	return h.recoveryRequired
}

func runDraftJSON(t *testing.T, root string, stdin *strings.Reader, arguments ...string) wireEnvelope {
	t.Helper()
	app := cli.NewApp()
	if stdin != nil {
		app.Stdin = stdin
	}
	RegisterPortable(app)
	RegisterManagedReads(app)
	RegisterDraft(app)
	arguments = append([]string{"--store", root}, arguments...)
	var stdout, stderr bytes.Buffer
	status := app.Run(context.Background(), arguments, &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
	var envelope wireEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if status != envelope.ExitStatus {
		t.Fatalf("process status = %d, envelope status = %d", status, envelope.ExitStatus)
	}
	return envelope
}

func TestMoveUsesAcceptedPolicyEvenAfterStagingAChangeToIt(t *testing.T) {
	root := managedFixture(t)
	ctx := context.Background()
	if _, err := draft.SchemaCopy(ctx, root, "journal-entry@v1", draft.SchemaCopyOptions{}); err != nil {
		t.Fatal(err)
	}
	const journal = "2026-02-01.md"
	if _, err := draft.New(ctx, root, "journal-entry@v1", journal, draft.NewOptions{
		Description: "Daily evidence.", Fields: []byte("date: 2026-02-01\n"), Body: []byte("# Entry\n\nSee [[topics/why-files]].\n"),
	}); err != nil {
		t.Fatal(err)
	}
	managedGit(t, root, "add", "--all")
	managedGit(t, root, "commit", "--no-verify", "-m", "Record historical evidence")
	name := filepath.Join(root, ".engram", "schemas", "journal-entry@v1.md")
	schema, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, bytes.Replace(schema, []byte("append-only: true"), []byte("append-only: false"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	managedGit(t, root, "add", "--all")
	index := managedGit(t, root, "write-tree")
	var preview string
	for _, dry := range []bool{true, false} {
		args := []string{"mv", "topics/why-files.md", "topics/renamed.md", "--format", "json"}
		if dry {
			args = append(args, "--dry-run")
		}
		got := runDraftJSON(t, root, nil, args...)
		assertEnvelope(t, got, "mv", cli.OutcomeError, 2)
		if got.Error == nil || got.Error.Kind != cli.ErrorConflict || !strings.Contains(got.Error.Message, "E502") || !strings.Contains(got.Error.Message, journal) {
			t.Fatalf("expected a protected inbound link conflict, got %#v", got.Error)
		}
		if !dry && preview != got.Error.Message {
			t.Fatalf("dry run %q, actual %q", preview, got.Error.Message)
		}
		preview = got.Error.Message
		if managedGit(t, root, "write-tree") != index || managedGit(t, root, "diff") != "" || managedGit(t, root, "ls-files", "--others") != "" {
			t.Fatal("blocked move changed the index or working draft")
		}
	}
}

func TestMoveTextShowsResolutionAndRoutineWarning(t *testing.T) {
	root := managedFixture(t)
	const support = "topics/.engram/routines/sweep/notes.md"
	directory := filepath.Dir(filepath.Join(root, support))
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "ROUTINE.md"), []byte("---\nengram: routine/v2\nname: sweep\ndescription: Check topics.\ncron: \"0 3 * * *\"\n---\n# Sweep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, support), []byte("See [[topics/why-files]].\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appendFile(t, filepath.Join(root, "topics", "README.md"), "\n<!-- engram:routines -->\n- sweep — `0 3 * * *` UTC — Check topics.\n<!-- /engram:routines -->\n")
	app := cli.NewApp()
	RegisterDraft(app)
	for _, dry := range []bool{true, false} {
		args := []string{"--store", root, "mv", "topics/why-files.md", "topics/renamed.md"}
		if dry {
			args = append(args, "--dry-run")
		}
		var stdout, stderr bytes.Buffer
		if code := app.Run(context.Background(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		for _, want := range []string{".engram/schemas/note@v1.md", "editable", "Warning", support, "new external authorization"} {
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("missing %q in %s", want, stdout.String())
			}
		}
	}
}

func TestMoveRefusesChangedAcceptedTipAtPublication(t *testing.T) {
	root := managedFixture(t)
	ctx := context.Background()
	_, locker, audit, failure := openDraft(ctx, &cli.Invocation{Globals: cli.GlobalOptions{Store: root, StoreSet: true}})
	if failure != nil {
		t.Fatalf("open draft: %v", failure.Error)
	}
	locker.expectedTip = audit.Tip
	plan, _, err := draft.PlanMove(ctx, root, "topics/why-files.md", "topics/renamed.md", draft.MoveOptions{Accepted: audit.Snapshots[audit.Tip]})
	if err != nil {
		t.Fatal(err)
	}
	// The draft bytes still match every capture when only HEAD advances.
	managedGit(t, root, "commit", "--allow-empty", "--no-verify", "-m", "Advance accepted tip")
	if err := plan.PublishWith(ctx, locker); draft.KindOf(err) != draft.ErrorConcurrency || !strings.Contains(err.Error(), "accepted tip changed") {
		t.Fatalf("expected a stale move plan, got %v", err)
	}
	if got := managedGit(t, root, "status", "--porcelain"); got != "" {
		t.Fatalf("stale plan changed the draft: %s", got)
	}
}
