package outergit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestNoAmbientRepositoryOrConfiguration(t *testing.T) {
	_, foreign := fixture(t, gitraw.SHA1)
	oid := strings.TrimSpace(foreign.must(t, strings.Join(privateMarkers, "\n"), "hash-object", "-w", "--stdin"))
	home := t.TempDir()
	cfg := filepath.Join(home, ".gitconfig")
	trace := filepath.Join(home, "trace")
	if err := os.WriteFile(cfg, []byte("[url \"file:///synthetic/\"]\n\tinsteadOf = fixture:\n[include]\n\tpath = injected\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "injected"), []byte("[invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "template-marker"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_SYSTEM": cfg, "GIT_CONFIG_GLOBAL": cfg,
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": cfg,
		"GIT_TRACE": trace, "GIT_TRACE2_EVENT": trace, "GIT_TEMPLATE_DIR": home,
		"GIT_DIR": foreign.root, "GIT_COMMON_DIR": foreign.root, "GIT_WORK_TREE": home,
		"GIT_OBJECT_DIRECTORY":             filepath.Join(foreign.root, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(foreign.root, "objects"),
		"GIT_EXEC_PATH":                    home, "GIT_DEFAULT_HASH": "sha256", "GIT_ASKPASS": cfg,
		"GIT_INDEX_FILE": filepath.Join(home, "index"), "ENGRAM_TEST_PRIVATE": errPrivate.Error(),
		"AGE_PLUGIN_PATH": home, "GIT_ALLOW_PROTOCOL": "file",
	} {
		t.Setenv(key, value)
	}
	c, r := fixture(t, gitraw.SHA1)
	if r.root == foreign.root || r.must(t, "", "rev-parse", "--is-bare-repository") != "true\n" {
		t.Fatal("not an independent bare repository")
	}
	if info, err := os.Stat(r.root); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("non-private root")
	}
	for _, name := range []string{"objects/info/alternates", "objects/info/http-alternates", "hooks", "template-marker", "index", "shallow", "info/grafts"} {
		if _, err := os.Lstat(filepath.Join(r.root, name)); !os.IsNotExist(err) {
			t.Fatal("unexpected context entry", name)
		}
	}
	if _, err := r.run(t.Context(), nil, 128, "cat-file", "-e", oid); err == nil {
		t.Fatal("alternate resolved")
	}
	if got := r.must(t, "", "config", "--list"); strings.Contains(got, "insteadOf") || strings.Contains(got, home) {
		t.Fatal("config leak")
	}
	cmd := r.command(t.Context(), "version")
	if cmd.Dir != r.root || strings.Contains(strings.Join(cmd.Env, "\n"), foreign.root) ||
		strings.Contains(strings.Join(cmd.Env, "\n"), home) || strings.Contains(strings.Join(cmd.Env, "\n"), errPrivate.Error()) {
		t.Fatal("foreign process inputs")
	}
	create(t, c)
	if len(foreign.all(t)) != 1 || containsMarker(r.all(t), privateMarkers...) {
		t.Fatal("foreign objects crossed the boundary")
	}
	if _, err := os.Lstat(trace); !os.IsNotExist(err) {
		t.Fatal("trace enabled")
	}
}

func TestOccupiedMissingOrReplacedDestination(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	ctx := t.Context()
	a := create(t, c)
	p, d := pair(t, c, a.Tip)
	r.must(t, "", "update-ref", "refs/tags/extra", a.Tip)
	e, err := c.Advance(ctx, a.Tip, allow, p, d)
	requireFailure(t, e, err, ErrChanged)
	r.must(t, "", "update-ref", "-d", c.Ref, a.Tip)
	e, err = c.Create(ctx, signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrChanged)
	r.must(t, "", "update-ref", "-d", "refs/tags/extra", a.Tip)
	e, err = c.Advance(ctx, a.Tip, allow, p, d)
	requireFailure(t, e, err, ErrChanged)
	if len(r.packs) != 1 || r.must(t, "", "for-each-ref") != "" {
		t.Fatal("branch was recreated")
	}

	other, replaced := fixture(t, gitraw.SHA1)
	other.Transport = r
	e, err = other.Create(ctx, signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrUnavailable)
	// Replace the physical destination while keeping the same name.
	old := replaced.root
	moved := old + "-moved"
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(moved); err != nil {
			t.Error(err)
		}
	})
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	other.Transport = replaced
	e, err = other.Create(ctx, signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrUnavailable)
}

type alteredView struct {
	Transport
	ad func(Advertisement) Advertisement
}

func (v alteredView) Advertise(ctx context.Context, b Binding) (Advertisement, error) {
	a, err := v.Transport.Advertise(ctx, b)
	return v.ad(a), err
}

func TestInvalidRefAndAdvertisement(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	for _, ref := range []string{"", "HEAD", "refs/tags/tag", "refs/heads/", "refs/heads/a/", "refs/heads/b/c.lock",
		"refs/heads/x..y", "refs/heads/.hidden", "refs/heads/a@{b", "refs/heads/x.", "refs/heads/x\xff",
		"refs/heads/a\n", "refs/heads/*", "refs/heads/a:b", "refs/heads/" + strings.Repeat("x", 1014)} {
		bad := c
		bad.Ref = ref
		if bad.valid() {
			t.Fatal("invalid ref accepted")
		}
	}
	id := strings.Repeat("a", 40)
	ref := id + "\t" + c.Ref + "\n"
	for _, listing := range []string{"", ref + ref, strings.TrimSuffix(ref, "\n"), strings.ToUpper(id) + ref[40:],
		strings.Repeat("0", 40) + ref[40:], id + "\trefs/heads/substitution\n", ref + "extra\n"} {
		c.Transport = alteredView{r, func(a Advertisement) Advertisement { a.Refs = listing; a.VerifiedEmpty = false; return a }}
		if _, err := c.advertise(t.Context()); !errors.Is(err, ErrChanged) {
			t.Fatal("invalid advertisement accepted")
		}
	}
	c.Transport = alteredView{r, func(a Advertisement) Advertisement { a.Destination[0] ^= 1; return a }}
	e, err := c.Create(t.Context(), signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrChanged)
	if len(r.packs) != 0 {
		t.Fatal("sent to substituted destination")
	}
}

type noClosure struct{ Transport }

func (v noClosure) CompareAndSwap(ctx context.Context, u Update, p io.Reader) (LocalResult, error) {
	result, err := v.Transport.CompareAndSwap(ctx, u, p)
	result.Closed = false
	return result, err
}

func TestMissingClosureAndUnstableReadback(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	c.Transport = noClosure{r}
	e, err := c.Create(t.Context(), signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrUncertain)
	if e.Local.Closed || !e.Local.CASAttempted {
		t.Fatal("fabricated local completion")
	}
	count := 0
	c.Transport = alteredView{r, func(a Advertisement) Advertisement {
		count++
		if count == 2 {
			a.Refs = strings.Repeat("1", 40) + a.Refs[40:]
		}
		return a
	}}
	if tip, err := c.Observe(t.Context(), e.Tip); tip != "" || !errors.Is(err, ErrChanged) {
		t.Fatal("unstable observation accepted")
	}
	c.Transport = r
	p, d := pair(t, c, e.Tip)
	r.afterUpdate = func(u Update) error {
		// A dishonest view exposes only P1. Its presence does not suffice.
		r.must(t, "", "update-ref", u.Ref, u.Intermediate, u.Tip)
		return nil
	}
	u, err := c.Advance(t.Context(), e.Tip, allow, p, d)
	requireFailure(t, u, err, ErrUncertain)
	if !u.PairAttempted() || !u.Local.Closed || len(r.packs) != 2 {
		t.Fatal("missing local pair attempt")
	}
	if tip, err := c.Observe(t.Context(), e.Tip); tip != "" || !errors.Is(err, ErrInvalid) {
		t.Fatal("P1-only tip accepted")
	}
}

func TestBareRejectsUnrelatedObject(t *testing.T) {
	_, r := fixture(t, gitraw.SHA1)
	r.must(t, errPrivate.Error(), "hash-object", "-w", "--stdin")
	s := make(objectSet)
	if _, err := s.build(r.Format, "", signed(Authorize, "", controls("one"))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.roundTrip(t.Context(), r.Format, s); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted extra unreachable object")
	}
	var w = boundedOutput{max: 1}
	if _, err := io.Copy(&w, bytes.NewReader([]byte("xx"))); !errors.Is(err, ErrLimit) {
		t.Fatal("Git output unbounded")
	}
}

func TestVerificationPrecedesGit(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	// The receiver already has its trusted executable. Make starting a
	// new staging repository impossible and check the order of failures.
	t.Setenv("PATH", t.TempDir())
	a := signed(Authorize, "", controls("one"))
	a.Signature[0] ^= 1
	e, err := c.Create(t.Context(), a, allow)
	requireFailure(t, e, err, ErrUnverified)
	a.Signature[0] ^= 1
	e, err = c.Create(t.Context(), a, allow)
	requireFailure(t, e, err, ErrUnavailable)
	c.Verify = nil
	e, err = c.Create(t.Context(), a, allow)
	requireFailure(t, e, err, ErrInvalid)
	if len(r.packs) != 0 {
		t.Fatal("failed preflight reached receiver")
	}
}

type stalledTransport struct {
	Transport
	stream io.ReadCloser
}

func (s stalledTransport) Objects(context.Context, Binding, string) (io.ReadCloser, error) {
	return s.stream, nil
}

type stalledStream struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (s stalledStream) Read(p []byte) (int, error) {
	s.cancel()
	return s.PipeReader.Read(p)
}

func TestCancellationInterruptsObjectRead(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	a := create(t, c)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	defer writer.Close()
	c.Transport = stalledTransport{r, stalledStream{reader, cancel}}
	if tip, err := c.Observe(ctx, a.Tip); tip != "" || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled stream produced an observation")
	}
}
