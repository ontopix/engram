package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/commands"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/treeimage"
)

const (
	day         = "2026-03-01T00:00:00Z"
	noon        = "2026-03-01T12:00:00Z"
	next        = "2026-03-02T00:00:00Z"
	routinePath = ".engram/routines/daily"
	recordPath  = "summary.md"
	original    = "---\ntype: note@v1\ndescription: Daily consolidation.\n---\n# Summary\n"
	output      = original + "\nObserved decision A (synthetic source S1).\n"
)

func clock() time.Time { return time.Date(2026, 3, 2, 1, 0, 0, 0, time.UTC) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, name string, b []byte) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(name), 0700))
	must(t, os.WriteFile(name, b, 0600))
}

func engram(t *testing.T, args ...string) {
	t.Helper()
	var out bytes.Buffer
	app := cli.NewApp()
	commands.RegisterReference(app)
	if code := app.Run(t.Context(), append([]string{"--format", "json"}, args...), &out, &out); code != 0 {
		t.Fatalf("engram %v exited %d: %s", args, code, out.String())
	}
}

func accept(t *testing.T, store string, paths ...string) {
	t.Helper()
	engram(t, append([]string{"--store", store, "add"}, paths...)...)
	engram(t, "--store", store, "commit", "--no-sync", "-m", "Synthetic consolidation")
}

func config(t *testing.T, root, name, value string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", root, "config", "--local", name, value)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	must(t, cmd.Run())
}

func location(root string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(root)}
	return u.String()
}

func fixture(t *testing.T, named bool) request {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA", "XDG_DATA_HOME"} {
		t.Setenv(key, home)
	}
	write(t, filepath.Join(home, ".gitconfig"), []byte("[user]\nname = Fixture\nemail = test@example.test\n[commit]\ngpgsign = false\n"))
	root := filepath.Join(t.TempDir(), "machine-a")
	state := ""
	if named {
		state = "state: progress\n"
	}
	write(t, filepath.Join(root, routinePath, "ROUTINE.md"), []byte("---\nengram: routine/v2\nname: daily\ndescription: Consolidates a day.\ncron: \"0 0 * * *\"\n"+state+"---\nRead [[summary]].\n"))
	write(t, filepath.Join(root, routinePath, "assets", "data.bin"), []byte{0, 255})
	write(t, filepath.Join(root, recordPath), []byte(original))
	write(t, filepath.Join(root, "README.md"), []byte("---\ndescription: Synthetic fixture.\ncatalog: none\n---\n# Map\n<!-- engram:routines -->\n- daily — "+"`0 0 * * *`"+" UTC — Consolidates a day.\n<!-- /engram:routines -->\n"))
	engram(t, "init", root)
	config(t, root, "remote.origin.url", location(root))
	host := t.TempDir()
	must(t, os.Chmod(host, 0700))
	r := request{checkout: root, host: host, machine: "a", routine: routinePath, stream: "daily",
		target: target{"origin", "refs/heads/shared", digest([]byte("engram-shared-v1\x00" + location(root) + "\x00refs/heads/shared"))},
		from:   day, until: next, through: next, record: recordPath, sha256: digest([]byte(output))}
	return observe(t, r, root)
}

// Simulate the external verifier. Read the selected raw object, even when
// the checked-out bytes disagree. Never use a user's remote or credentials.
func observe(t *testing.T, r request, source string) request {
	t.Helper()
	repo, err := gitraw.Discover(t.Context(), source)
	must(t, err)
	view, _, err := repo.SnapshotSource(t.Context(), *repo.Head)
	must(t, err)
	tree, err := snapshot.Load(view)
	must(t, err)
	image, err := treeimage.FromSnapshot(tree, nil)
	must(t, err)
	r.snapshot = filepath.Join(t.TempDir(), "export")
	must(t, treeimage.Materialize(r.snapshot, image, false))
	r.localRef, r.localTip, r.confirmed = repo.HeadRef, repo.Head.String(), true
	r.commit, r.observedTip, r.observedAt = repo.Head.String(), repo.Head.String(), clock().Format(time.RFC3339)
	return r
}

func clone(t *testing.T, r request) request {
	t.Helper()
	source := location(r.checkout)
	r.machine = "b"
	r.checkout = filepath.Join(t.TempDir(), "machine-b")
	engram(t, "clone", source, r.checkout)
	config(t, r.checkout, "user.name", "Fixture")
	config(t, r.checkout, "user.email", "test@example.test")
	return r
}

func run(t *testing.T, r request, action string) *response {
	t.Helper()
	r.action = action
	result, err := execute(t.Context(), r, clock, nil)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return result
}

func blocked(t *testing.T, r request, action, reason string) {
	t.Helper()
	r.action = action
	result, err := execute(t.Context(), r, clock, nil)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("%s = %+v, %v; want error containing %q", action, result, err, reason)
	}
}

func initialize(t *testing.T, r request) request {
	t.Helper()
	r.approve = run(t, r, "inspect").Binding
	r.approve = run(t, r, "init").Binding
	return r
}

func reserve(t *testing.T, r request) request {
	t.Helper()
	out := run(t, r, "begin")
	if out.Outcome != "reserved" {
		t.Fatal(out)
	}
	r.key = out.Operation.Key
	return r
}

func acceptedRun(t *testing.T, r request) request {
	t.Helper()
	write(t, filepath.Join(r.checkout, recordPath), []byte(output))
	accept(t, r.checkout, recordPath)
	// Lost local writer response. Never issue a second write on retry.
	if out := run(t, r, "begin"); out.Outcome != "existing" || out.Operation.Key != r.key {
		t.Fatal(out)
	}
	run(t, r, "accepted")
	return r
}

func TestTwoMachinesRecoverAndTransfer(t *testing.T) {
	a := initialize(t, fixture(t, true))
	b := clone(t, a)
	blocked(t, b, "begin", "wrong owner")
	a.through = noon
	a = reserve(t, a)
	blocked(t, a, "accepted", "one accepted change")
	blocked(t, a, "deliver", "shared output changed")
	a = acceptedRun(t, a)
	blocked(t, a, "published", "publication")
	blocked(t, a, "review", "coverage")
	b.replaces, b.approve = a.approve, run(t, b, "inspect").Binding
	blocked(t, b, "authorize", "pending receipts")

	// B's verified branch already satisfies A's intent under a distinct SHA.
	// A's original local commit need not occur in the shared lineage.
	write(t, filepath.Join(b.checkout, "other.md"), []byte(original))
	write(t, filepath.Join(b.checkout, recordPath), []byte(output))
	accept(t, b.checkout, recordPath, "other.md")
	a = observe(t, a, b.checkout)
	blocked(t, a, "published", "missing")
	config(t, a.checkout, "remote.peer.url", location(b.checkout))
	engram(t, "--store", a.checkout, "pull", "peer", "main")
	pub := run(t, a, "published")
	if pub.Operation.Local == a.commit || pub.Operation.Publication.Commit != a.commit {
		t.Fatal(pub)
	}
	if again := run(t, a, "begin"); again.Outcome != "existing" || again.Operation.Phase != published {
		t.Fatal(again)
	}
	blocked(t, a, "review", "coverage")
	config(t, a.checkout, "remote.origin.url", "file:///changed")
	blocked(t, a, "deliver", "destination")
	config(t, a.checkout, "remote.origin.url", location(a.checkout))
	unconfirmed := a
	unconfirmed.confirmed = false
	blocked(t, unconfirmed, "deliver", "publication")
	if run(t, a, "status").Operation.Phase != published {
		t.Fatal("unconfirmed delivery changed phase")
	}
	a.action = "deliver"
	_, err := execute(t.Context(), a, clock, func(name string, d delivery) error {
		must(t, saveFile(name, d, true))
		return errors.New("lost acknowledgement")
	})
	if err == nil || !strings.Contains(err.Error(), "uncertain") {
		t.Fatal(err)
	}
	status := run(t, a, "status")
	if status.Operation.Phase != sending || status.Cursor.Format(time.RFC3339) != day {
		t.Fatal(status)
	}
	blocked(t, a, "review", "coverage")
	if got := run(t, a, "reconcile"); got.Operation.Phase != delivered || got.Cursor.Format(time.RFC3339) != noon {
		t.Fatal(got)
	}
	if got := run(t, a, "deliver"); got.Outcome != "existing" {
		t.Fatal(got)
	}
	blocked(t, a, "review", "coverage")
	a.until = noon
	run(t, a, "review")
	files, err := filepath.Glob(filepath.Join(a.host, "delivery-*"))
	must(t, err)
	if len(files) != 1 {
		t.Fatal(files)
	}
	b = observe(t, b, b.checkout)
	receipt, err := os.ReadFile(files[0])
	must(t, err)
	must(t, os.Remove(files[0]))
	blocked(t, b, "authorize", "unconfirmed")
	write(t, files[0], receipt)
	grant := run(t, b, "authorize")
	if grant.Grant.stateKey() == pub.Grant.stateKey() || grant.Cursor.Format(time.RFC3339) != noon {
		t.Fatal(grant)
	}
	blocked(t, a, "begin", "wrong owner")
	b.through = noon
	if got := run(t, b, "begin"); got.Outcome != "existing" || got.Operation.Key != a.key {
		t.Fatal(got)
	}
	b.from, b.through, b.sha256 = noon, next, digest([]byte(output+"Second half.\n"))
	b = reserve(t, b)
	blocked(t, b, "review", "coverage")
}

func TestStatelessRaceAndUnknownDelivery(t *testing.T) {
	r := initialize(t, fixture(t, false))
	if run(t, r, "status").Grant.stateKey() != "" {
		t.Fatal("invented named state")
	}
	b := clone(t, r)
	b.machine = r.machine
	blocked(t, b, "begin", "wrong owner")
	var wg sync.WaitGroup
	results := make(chan string, 2)
	r.action = "begin"
	for range 2 {
		wg.Go(func() {
			out, err := execute(t.Context(), r, clock, nil)
			if err != nil {
				t.Error(err)
				return
			}
			results <- out.Outcome
		})
	}
	wg.Wait()
	close(results)
	seen := map[string]int{}
	for outcome := range results {
		seen[outcome]++
	}
	if seen["existing"] != 1 || seen["reserved"] != 1 {
		t.Fatal(seen)
	}
	r.key = run(t, r, "status").Operation.Key
	r = acceptedRun(t, r)
	r = observe(t, r, r.checkout)
	run(t, r, "published")
	r.action = "deliver"
	attempts := 0
	for range 2 {
		_, err := execute(t.Context(), r, clock, func(string, delivery) error {
			attempts++
			return errors.New("timeout")
		})
		if err == nil {
			t.Fatal("ambiguous request reported success")
		}
	}
	if attempts != 1 {
		t.Fatal(attempts)
	}
	blocked(t, r, "reconcile", "unconfirmed")
	blocked(t, r, "review", "coverage")
	must(t, saveFile(receiptPath(r.host, r.key), delivery{r.key, "wrong"}, true))
	blocked(t, r, "deliver", "conflicting")
	if got := run(t, r, "status"); got.Operation.Phase != sending || got.Cursor.Format(time.RFC3339) != day {
		t.Fatal(got)
	}
}

func TestInvalidEvidenceAndState(t *testing.T) {
	r := fixture(t, true)
	// Since rc.14 engram init creates the checkout identifier itself; a
	// refused step must neither allocate nor replace it.
	nonce := filepath.Join(r.checkout, ".git", "engram", "sync", "checkout-id")
	before, _ := os.ReadFile(nonce)
	blocked(t, r, "begin", "lock")
	blocked(t, r, "init", "reviewed")
	if after, _ := os.ReadFile(nonce); string(after) != string(before) {
		t.Fatal("changed nonce before authorization")
	}
	r = initialize(t, r)
	id, err := os.ReadFile(nonce)
	must(t, err)
	must(t, os.Remove(nonce))
	blocked(t, r, "begin", "wrong owner")
	if _, err := os.Stat(nonce); !os.IsNotExist(err) {
		t.Fatal("missing nonce silently replaced")
	}
	write(t, nonce, id)
	blocked(t, r, "init", "empty")
	config(t, r.checkout, "remote.origin.pushurl", "file:///different")
	blocked(t, r, "begin", "split")
	config(t, r.checkout, "remote.origin.pushurl", location(r.checkout))
	for name, change := range map[string]func(*request){
		"stale":         func(x *request) { x.observedAt = clock().Add(-6 * time.Minute).Format(time.RFC3339) },
		"future":        func(x *request) { x.observedAt = clock().Add(time.Second).Format(time.RFC3339) },
		"remote":        func(x *request) { x.Remote = "another" },
		"ref":           func(x *request) { x.Ref = "refs/heads/main" },
		"destination":   func(x *request) { x.Destination = "other" },
		"unverified":    func(x *request) { x.observedTip = "" },
		"short":         func(x *request) { x.commit = x.commit[:7]; x.observedTip = x.commit },
		"working draft": func(x *request) { x.snapshot = x.checkout },
		"missing":       func(x *request) { x.routine = "other/" + x.routine },
		"zero coverage": func(x *request) { x.through = day },
		"gap":           func(x *request) { x.from = noon },
		"wrong path":    func(x *request) { x.record = "../summary.md" },
		"bad digest":    func(x *request) { x.sha256 = "123" },
	} {
		t.Run(name, func(t *testing.T) { x := r; change(&x); blocked(t, x, "begin", "") })
	}
	nested := r
	nested.host = filepath.Join(r.checkout, "state")
	must(t, os.Mkdir(nested.host, 0700))
	blocked(t, nested, "init", "outside")
	write(t, journal.Path(filepath.Join(r.checkout, ".git")), []byte("recovery"))
	blocked(t, r, "begin", "recovery")
	must(t, os.Remove(journal.Path(filepath.Join(r.checkout, ".git"))))
	write(t, filepath.Join(r.snapshot, recordPath), []byte(output))
	blocked(t, r, "begin", "disagree")
	r = observe(t, r, r.checkout)
	file := filepath.Join(r.host, stateFile)
	data, err := os.ReadFile(file)
	must(t, err)
	for n, bad := range [][]byte{nil, {}, []byte("{}"), bytes.Replace(data, []byte("progress"), []byte("tampered"), 1), bytes.Replace(data, []byte("\"version\":1"), []byte("\"version\":2"), 1)} {
		t.Run(fmt.Sprint("damaged-", n), func(t *testing.T) {
			if bad == nil {
				must(t, os.Remove(file))
			} else {
				write(t, file, bad)
			}
			blocked(t, r, "begin", "reconcile")
			blocked(t, r, "init", "empty")
		})
	}
}

func TestSharedEnvelope(t *testing.T) {
	const valid = `{"version":1,"command":"shared","exit_status":0,"error":null,"outcome":"ok","result":{
		"remote":"origin","remote_ref":"refs/heads/shared","destination_id":"dest","base":"dest:abc",
		"read_commit":"abc","observed_tip":"abc","observed_at":"2026-03-02T01:00:00Z",
		"local_tip":"abc","local_ref":"refs/heads/main","refreshed":true,"recovery":false,
		"publication":"confirmed","validation":{"status":"complete","findings":[]}}}`
	file := filepath.Join(t.TempDir(), "pin.json")
	write(t, file, []byte(valid))
	var r request
	must(t, r.readPin(file))
	if !r.confirmed || r.commit != "abc" || r.Ref != "refs/heads/shared" || r.localRef != "refs/heads/main" {
		t.Fatal("incorrect shared projection")
	}
	for _, bad := range []string{"", "{}", valid + valid, strings.Replace(valid, "complete", "indeterminate", 1),
		strings.Replace(valid, "dest:abc", "dest:def", 1), strings.Replace(valid, "true", "false", 1),
		strings.Replace(valid, "false", "true", 1), strings.Replace(valid, "confirmed", "unknown", 1)} {
		write(t, file, []byte(bad))
		if r.readPin(file) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	var fields map[string]any
	must(t, json.Unmarshal([]byte(valid), &fields))
	for key := range fields["result"].(map[string]any) {
		if key != "recovery" && key != "validation" && key != "refreshed" {
			continue
		}
		var broken map[string]any
		must(t, json.Unmarshal([]byte(valid), &broken))
		delete(broken["result"].(map[string]any), key)
		data, err := json.Marshal(broken)
		must(t, err)
		write(t, file, data)
		if r.readPin(file) == nil {
			t.Fatal(key)
		}
	}
}

func TestRoutineReauthorization(t *testing.T) {
	r := initialize(t, fixture(t, true))
	initial := run(t, r, "status")
	path := filepath.Join(r.checkout, routinePath, "assets/data.bin")
	write(t, path, []byte{0, 254})
	blocked(t, r, "begin", "clean")
	// Discovery and dirty checkout bytes cannot change the approved export.
	if run(t, r, "inspect").Binding != r.approve {
		t.Fatal("consulted working draft")
	}
	accept(t, r.checkout, routinePath+"/assets/data.bin")
	r = observe(t, r, r.checkout)
	blocked(t, r, "begin", "new authorization")
	r.replaces, r.approve = r.approve, run(t, r, "inspect").Binding
	changed := run(t, r, "authorize")
	if initial.Grant.stateKey() != changed.Grant.stateKey() || initial.Grant.Tree == changed.Grant.Tree {
		t.Fatal(changed)
	}
	engram(t, "--store", r.checkout, "mv", recordPath, "renamed.md")
	accept(t, r.checkout, recordPath, "renamed.md", routinePath+"/ROUTINE.md")
	r = observe(t, r, r.checkout)
	blocked(t, r, "begin", "new authorization")
	must(t, os.Symlink("data.bin", filepath.Join(r.snapshot, routinePath, "assets/link")))
	blocked(t, r, "inspect", "validation")
}

func TestFramingAndStateIdentity(t *testing.T) {
	tree := func(name, b string) string {
		return routineDigest(&snapshot.Tree{Files: map[string]snapshot.File{"r/" + name: {Data: []byte(b)}}}, "r")
	}
	if tree("a", "bc") == tree("ab", "c") {
		t.Fatal("ambiguous tree hash")
	}
	b := binding{Store: "a", State: "cursor", Routine: "before"}
	key := b.stateKey()
	b.Routine = "after"
	if b.stateKey() != key {
		t.Fatal("move lost named state")
	}
	b.State = "other"
	if b.stateKey() == key {
		t.Fatal("state names collided")
	}
}
