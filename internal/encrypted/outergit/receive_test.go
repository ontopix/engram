package outergit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

// The synthetic controller checks each signature and link before recording
// a hold past its pinned floor. Full verification remains a separate pass.
type restrictions struct {
	binding     Binding
	floor       string
	starts      int
	seen, holds []string
	failAt      string
}

func (r *restrictions) begin(_ context.Context, b Binding, floor string) (Step, error) {
	r.starts++
	if b != r.binding || floor != r.floor {
		return nil, errPrivate
	}
	var previous Entry
	reached := false
	return func(ctx context.Context, e Entry) error {
		r.seen = append(r.seen, e.ID)
		if err := verifyFixtureEntry(previous, e); err != nil {
			return err
		}
		if reached && (e.Kind == Authorize || e.Kind == Policy) {
			if e.ID == r.failAt {
				return errPrivate
			}
			r.holds = append(r.holds, e.ID)
		}
		reached = reached || e.ID == floor
		previous = e
		return ctx.Err()
	}, nil
}

func TestReceiveHoldsAuthorizationBeforeIllegalData(t *testing.T) {
	c, r := fixture(t, gitraw.SHA256)
	ctx := t.Context()
	d1 := genesis(t, c)
	hold := &restrictions{binding: c.Binding, floor: d1.Tip}
	if tip, err := c.Receive(ctx, d1.Tip, hold.begin); err != nil || tip != d1.Tip {
		t.Fatalf("base observation: %v", err)
	}
	// Preparing and then refusing a local A must never run the receive
	// callback. Even a successful publication has a separate read-back.
	a := signed(Authorize, d1.Tip, controls("two"))
	refuse := func(context.Context, Update) error { return errPrivate }
	e, err := c.Advance(ctx, d1.Tip, refuse, a)
	requireFailure(t, e, err, ErrBlocked)
	a2, err := c.Advance(ctx, d1.Tip, allow, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(ctx, d1.Tip); err != nil {
		t.Fatal(err)
	}
	if hold.starts != 1 || len(hold.seen) != 3 || len(hold.holds) != 0 {
		t.Fatal("receive effects escaped their observation")
	}
	hold.seen = nil

	// Bypass publication checks on the disposable receiver to supply a
	// well-framed, signed D2 immediately after A2, a forbidden transition.
	s := make(objectSet)
	d2, err := s.build(c.Format, a2.Tip, data(a2.Tip, "illegal"))
	if err != nil {
		t.Fatal(err)
	}
	for id, o := range s {
		got := r.must(t, string(o.Data), "hash-object", "--no-filters", "-w", "-t", string(o.Type), "--stdin")
		if got != id+"\n" {
			t.Fatal("unexpected object ID")
		}
	}
	r.must(t, "", "update-ref", c.Ref, d2, a2.Tip)
	c.Verify = func(context.Context, Binding, []Entry) error {
		t.Fatal("illegal line reached ordinary verifier")
		return nil
	}
	tip, err := c.Receive(ctx, d1.Tip, hold.begin)
	if tip != "" || !errors.Is(err, ErrInvalid) || hold.starts != 2 ||
		!slices.Equal(hold.seen, []string{d1.Expected, d1.Intermediate, d1.Tip, a2.Tip, d2}) ||
		!slices.Equal(hold.holds, []string{a2.Tip}) {
		t.Fatalf("lost hold or promoted illegal data: %v", err)
	}
}

// Supply raw, hash-correct batches even for object graphs a normal Git
// receiver would refuse to traverse. The order of frames is immaterial.
type batchView struct {
	Transport
	objects objectSet
	tip     string
}

func (v *batchView) Advertise(_ context.Context, b Binding) (Advertisement, error) {
	return Advertisement{Binding: b, Refs: v.tip + "\t" + b.Ref + "\n"}, nil
}

func (v *batchView) Objects(context.Context, Binding, string) (io.ReadCloser, error) {
	var raw bytes.Buffer
	for id, o := range v.objects {
		fmt.Fprintf(&raw, "%s %s %d\n", id, o.Type, len(o.Data))
		raw.Write(o.Data)
		raw.WriteByte('\n')
	}
	return io.NopCloser(&raw), nil
}

func (v *batchView) add(t *testing.T, e Envelope) string {
	t.Helper()
	id, err := v.objects.build(gitraw.SHA1, v.tip, e)
	if err != nil {
		t.Fatal(err)
	}
	v.tip = id
	return id
}

func (v *batchView) put(t *testing.T, kind gitraw.ObjectType, raw []byte) string {
	t.Helper()
	o, err := v.objects.put(gitraw.SHA1, kind, raw)
	if err != nil {
		t.Fatal(err)
	}
	return o.String()
}

func receivedBase(t *testing.T) (Client, *batchView, *restrictions) {
	t.Helper()
	v := &batchView{objects: make(objectSet)}
	b := Binding{Destination: [32]byte{1}, Format: gitraw.SHA1, Ref: "refs/heads/synthetic"}
	v.add(t, signed(Authorize, "", controls("one")))
	v.add(t, signed(Policy, v.tip, controls("one")))
	v.add(t, data(v.tip, "one"))
	return Client{b, v, verifyFixture}, v, &restrictions{binding: b, floor: v.tip}
}

func TestReceiveRejectsSuffixWithoutLosingHolds(t *testing.T) {
	for _, name := range []string{
		"target", "policy signature", "unauthenticated A", "wrong signed parent",
		"invalid tree", "missing tree", "noncanonical commit", "persistence",
		"late audit", "changed after steps",
	} {
		t.Run(name, func(t *testing.T) {
			c, v, r := receivedBase(t)
			a := signed(Authorize, r.floor, controls("two"))
			if name == "unauthenticated A" {
				a.Signature[0] ^= 1
			} else if name == "wrong signed parent" {
				a = signed(Authorize, strings.Repeat("a", 40), controls("two"))
			}
			a2 := v.add(t, a)
			wantHolds := []string{a2}
			wantSteps := 5
			wantErr := ErrRestriction
			switch name {
			case "invalid tree", "missing tree", "noncanonical commit":
				tree := strings.Repeat("a", 40)
				if name != "missing tree" {
					tree = v.put(t, gitraw.TypeTree, []byte("malformed"))
				}
				raw := commitBytes(tree, a2)
				if name == "noncanonical commit" {
					raw = append(raw, '\n')
				}
				v.tip = v.put(t, gitraw.TypeCommit, raw)
				wantSteps, wantErr = 4, ErrInvalid
			default:
				p := signed(Policy, a2, controls("two"))
				switch name {
				case "target":
					p = signed(Policy, a2, controls("substitution"))
				case "policy signature":
					p.Signature[0] ^= 1
				case "unauthenticated A", "wrong signed parent":
					wantHolds, wantSteps = nil, 4
				}
				p2 := v.add(t, p)
				v.add(t, data(p2, "two"))
				switch name {
				case "persistence":
					r.failAt = p2
				case "late audit", "changed after steps":
					wantHolds = append(wantHolds, p2)
					wantSteps = 6
					wantErr = ErrUnverified
					if name == "changed after steps" {
						wantErr = ErrChanged
						calls := 0
						c.Transport = alteredView{v, func(a Advertisement) Advertisement {
							calls++
							if calls == 3 {
								a.Destination[0] ^= 1
							}
							return a
						}}
					}
				}
			}
			verified := false
			c.Verify = func(ctx context.Context, b Binding, line []Entry) error {
				verified = true
				if !slices.Equal(r.holds, wantHolds) {
					t.Fatal("ordinary verification preceded restriction persistence")
				}
				if name == "late audit" {
					return errPrivate
				}
				return verifyFixture(ctx, b, line)
			}
			tip, err := c.Receive(t.Context(), r.floor, r.begin)
			if tip != "" || !errors.Is(err, wantErr) || strings.Contains(err.Error(), errPrivate.Error()) ||
				r.starts != 1 || len(r.seen) != wantSteps || !slices.Equal(r.holds, wantHolds) || verified != (wantSteps == 6) {
				t.Fatalf("unexpected result: steps=%d holds=%d verified=%v error=%v", len(r.seen), len(r.holds), verified, err)
			}
		})
	}
}

func TestReceiveCorruptFrameRequiresIntactCommitPath(t *testing.T) {
	for _, kind := range []gitraw.ObjectType{gitraw.TypeTree, gitraw.TypeBlob, gitraw.TypeCommit} {
		t.Run(string(kind), func(t *testing.T) {
			c, v, r := receivedBase(t)
			a2 := v.add(t, signed(Authorize, r.floor, controls("two")))
			p := signed(Policy, a2, controls("two"))
			p2 := v.add(t, p)
			id := p2
			switch kind {
			case gitraw.TypeTree:
				id = string(v.objects[p2].Data[5:45])
			case gitraw.TypeBlob:
				oid, err := objectID(c.Format, gitraw.TypeBlob, p.Signature)
				if err != nil {
					t.Fatal(err)
				}
				id = oid.String()
			}
			v.objects[id].Data[0] ^= 1
			tip, err := c.Receive(t.Context(), r.floor, r.begin)
			if tip != "" || !errors.Is(err, ErrInvalid) {
				t.Fatal("accepted corrupt object")
			}
			if kind == gitraw.TypeCommit {
				if r.starts != 0 {
					t.Fatal("trusted a corrupt parent path")
				}
			} else if len(r.seen) != 4 || !slices.Equal(r.holds, []string{a2}) {
				t.Fatal("corrupt payload concealed a valid hold")
			}
		})
	}
}

func TestReceiveRequiresProvenPathBeforeFactory(t *testing.T) {
	for _, name := range []string{"off-path floor", "missing parent", "merge", "malformed commit", "unstable tip", "substituted binding"} {
		t.Run(name, func(t *testing.T) {
			c, v, r := receivedBase(t)
			a2 := v.add(t, signed(Authorize, r.floor, controls("two")))
			tree := string(v.objects[a2].Data[5:45])
			switch name {
			case "off-path floor":
				// The requested ID is present in the batch, but only as a sibling.
				v.tip = r.floor
				r.floor = v.add(t, data(v.tip, "sibling"))
				v.tip = a2
			case "missing parent":
				delete(v.objects, r.floor)
			case "merge":
				raw := strings.Replace(string(commitBytes(tree, a2)), "author ", "parent "+r.floor+"\nauthor ", 1)
				v.tip = v.put(t, gitraw.TypeCommit, []byte(raw))
			case "malformed commit":
				v.tip = v.put(t, gitraw.TypeCommit, []byte("invalid"))
			default:
				calls := 0
				c.Transport = alteredView{v, func(a Advertisement) Advertisement {
					calls++
					if calls == 2 {
						if name == "unstable tip" {
							a.Refs = r.floor + "\t" + c.Ref + "\n"
						} else {
							a.Destination[0] ^= 1
						}
					}
					return a
				}}
			}
			if tip, err := c.Receive(t.Context(), r.floor, r.begin); tip != "" || err == nil || r.starts != 0 {
				t.Fatalf("unproven ancestry reached controller: %v", err)
			}
		})
	}
}

func TestReceiveRequiresIndependentVerifier(t *testing.T) {
	c, v, r := receivedBase(t)
	v.add(t, signed(Authorize, r.floor, controls("two")))
	for _, begin := range []BeginReceive{nil,
		func(context.Context, Binding, string) (Step, error) { return nil, nil },
		func(context.Context, Binding, string) (Step, error) { return nil, errPrivate },
	} {
		if tip, err := c.Receive(t.Context(), r.floor, begin); tip != "" || err == nil || strings.Contains(err.Error(), errPrivate.Error()) {
			t.Fatal("missing or failed verifier accepted")
		}
	}
	begin := func(context.Context, Binding, string) (Step, error) {
		return func(_ context.Context, e Entry) error {
			e.Record[0] ^= 1
			e.Signature[0] ^= 1
			for _, p := range e.Payloads {
				p[0] ^= 1
			}
			return nil
		}, nil
	}
	if tip, err := c.Receive(t.Context(), r.floor, begin); err != nil || tip != v.tip {
		t.Fatalf("callback changed ordinary verifier input: %v", err)
	}
}
