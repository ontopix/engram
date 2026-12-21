package access

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"slices"
	"testing"
)

func TestLatestRingCoversEarlierDirectoriesAndOnlyTheirWriters(t *testing.T) {
	ctx := t.Context()
	p1 := directory(1, 1, north)
	p1.Expires = now - 1
	dirs := []Directory{p1, directory(2, 2, north), directory(3, 3, north), directory(4, 3, north, south),
		directory(5, 3, Member{"env1", Reader, ""}, south)}
	ring := makeRing(t, dirs[4].Scope, "epoch1", "epoch2", "epoch3")
	ps := records(dirs)
	view := View{"env2", now, false}
	var calls int
	var last []byte
	h, err := codec.Audit(ctx, trust(), ring, ps, view, func(ctx context.Context, p Policy, k []byte) ([]byte, error) {
		calls++
		if p.Revision != int64(calls) || !bytes.Equal(k, secret(dirs[calls-1].Recipient)) {
			t.Fatal("wrong historical opening order or epoch identity")
		}
		last = k
		return opener(dirs)(ctx, p, k)
	})
	must(t, err)
	if calls != 5 || !bytes.Equal(last, make([]byte, len(last))) {
		t.Fatal("incomplete audit or uncleared key")
	}
	h.Writers(1)[0] = root
	must(t, h.CheckWriter(1, id(1), north.WriterKey))
	must(t, h.CheckWriter(4, id(4), north.WriterKey))
	rejected(t, h.CheckWriter(5, id(5), north.WriterKey)) // demoted
	rejected(t, h.CheckWriter(4, id(5), north.WriterKey))
	rejected(t, h.CheckWriter(4, id(4), root))
	rejected(t, h.CheckWriter(6, id(6), public(3)))
	if len(h.Writers(5)) != 0 || len(h.Writers(0)) != 0 {
		t.Fatal("unexpected fallback writer")
	}

	// The separate signature verifier can succeed for an unlisted reader's
	// own signing key. Neither that key nor a demoted writer may publish.
	data := []byte("synthetic-publication")
	key := syntheticKey(3)
	sig := ed25519.Sign(key, data)
	if !ed25519.Verify(key.Public().(ed25519.PublicKey), data, sig) {
		t.Fatal("invalid positive signature control")
	}
	rejected(t, h.CheckWriter(4, id(4), public(3)))
	former := syntheticKey(2)
	sig = ed25519.Sign(former, data)
	if !ed25519.Verify(former.Public().(ed25519.PublicKey), data, sig) {
		t.Fatal("invalid former writer signature control")
	}
	must(t, h.CheckWriter(4, id(4), public(2)))
	rejected(t, h.CheckWriter(5, id(5), public(2)))
	for _, v := range []View{{"env3", now, false}, {"safe1", now, false}, {"env2", 0, false}, {"env2", 1900, false}, {"env9", now, true}} {
		_, err := codec.Audit(ctx, trust(), ring, ps, v, opener(dirs))
		rejected(t, err)
	}
	for _, mutate := range []func([]Policy){
		func(p []Policy) { p[0].Superseded = true },
		func(p []Policy) { p[1].KeyStanzas++ },
		func(p []Policy) { p[0].AccessStanzas = 2 },
		func(p []Policy) { p[2].Revision++ },
		func(p []Policy) { p[2].ID = p[0].ID },
		func(p []Policy) { p[2].Channel = "untrusted" },
		func(p []Policy) { p[3].Epoch = 2 },
		func(p []Policy) { p[3].Superseded = true },
	} {
		altered := slices.Clone(ps)
		mutate(altered)
		got, err := codec.Audit(ctx, trust(), ring, altered, view, opener(dirs))
		rejected(t, err)
		if got != nil {
			t.Fatal("partial historical success")
		}
	}
	_, err = codec.Audit(ctx, trust(), ring, ps[1:], view, opener(dirs))
	rejected(t, err)
	_, err = codec.Audit(ctx, trust(), makeRing(t, dirs[4].Scope, "epoch9", "epoch2", "epoch3"), ps, view, opener(dirs))
	rejected(t, err)
	altered := slices.Clone(dirs)
	altered[3].Recipient = "epoch9"
	_, err = codec.Audit(ctx, trust(), ring, ps, view, opener(altered))
	rejected(t, err)
	_, err = codec.Audit(ctx, trust(), ring, ps, view, func(context.Context, Policy, []byte) ([]byte, error) {
		return nil, privateFailure
	})
	rejected(t, err)
}

func TestLifetimeRoleSeparationOnBothPaths(t *testing.T) {
	ctx := t.Context()
	other := Member{"env3", Writer, public(3)}
	dirs := []Directory{directory(1, 1, north, south), directory(2, 2, other), directory(3, 2, other)}
	dirs[1].Recovery, dirs[2].Recovery = "safe2", "safe2"
	v := View{"env3", now, false}
	h := audit(t, trust(), v, dirs...)
	for name, mutate := range map[string]func(*Directory){
		"member to epoch":          func(d *Directory) { d.Recipient = "env1" },
		"member to recovery":       func(d *Directory) { d.Recovery = "env2" },
		"recovery to epoch":        func(d *Directory) { d.Recipient = "safe1" },
		"recovery to member":       func(d *Directory) { d.Members[1].Recipient = "safe1" },
		"epoch to recovery":        func(d *Directory) { d.Recovery = "epoch1" },
		"epoch to member":          func(d *Directory) { d.Members[1].Recipient = "epoch1" },
		"removed member returns":   func(d *Directory) { d.Members[1] = south },
		"retired recovery returns": func(d *Directory) { d.Recovery = "safe1" },
		"retired writer returns":   func(d *Directory) { d.Members[1].WriterKey = north.WriterKey },
		"writer switches owner":    func(d *Directory) { d.Members[0].WriterKey, d.Members[1].WriterKey = public(4), public(3) },
		"administrator as writer":  func(d *Directory) { d.Members[1].WriterKey = root },
	} {
		t.Run(name, func(t *testing.T) {
			d := directory(4, 3, other, Member{"env4", Writer, public(4)})
			d.Recovery = "safe2"
			mutate(&d)
			r := reviewed(d)
			if _, err := h.Approve(ctx, r.Parent, r, now, nil); err != ErrHistory {
				t.Fatal("collision missed before proof or staging", err)
			}
			all := append(slices.Clone(dirs), d)
			ring := makeRing(t, d.Scope, "epoch1", "epoch2", d.Recipient)
			if _, err := codec.Audit(ctx, trust(), ring, records(all), v, opener(all)); err != ErrHistory {
				t.Fatal("collision missed during audit", err)
			}
		})
	}
	d := directory(4, 3, other)
	d.Recipient, d.Recovery = "epoch1", "safe2"
	r := reviewed(d)
	_, err := h.Approve(ctx, r.Parent, r, now, nil)
	rejected(t, err)
	_, err = codec.NewRing(ctx, d.Scope, [][]byte{secret("epoch1"), secret("epoch2"), secret("epoch1")})
	rejected(t, err)
}

func TestRotationAndWriterChanges(t *testing.T) {
	ctx := t.Context()
	d1 := directory(1, 1, north, south)
	v := View{"env1", now, false}
	h := audit(t, trust(), v, d1)
	for _, d := range []Directory{directory(2, 1, north), directory(2, 1, north, Member{"env3", Reader, ""}),
		directory(2, 1, south), directory(2, 1, north, south)} {
		if slices.Equal(d.Members, d1.Members) {
			d.Recovery = "safe2"
		}
		r := reviewed(d)
		if _, err := h.Approve(ctx, r.Parent, r, now, nil); err != ErrHistory {
			t.Fatal("unrotated removal approved")
		}
		both := []Directory{d1, d}
		_, err := codec.Audit(ctx, trust(), makeRing(t, d.Scope, "epoch1"), records(both), v, opener(both))
		rejected(t, err)
	}
	s := newLedger()
	d := directory(2, 2, north)
	r := reviewed(d)
	a, err := h.Approve(ctx, r.Parent, r, now, nil)
	must(t, err)
	if !slices.Equal(a.Recipients(), []string{"env1", "safe1"}) {
		t.Fatal("removed recipient retained")
	}
	both := []Directory{d1, d}
	_, err = codec.Audit(ctx, trust(), makeRing(t, d.Scope, "epoch1", "epoch2"), records(both), View{"env2", now, false}, opener(both))
	rejected(t, err)
	d = directory(2, 2, north, south)
	d.Recovery = "safe2"
	r = reviewed(d)
	_, err = h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err)
	r.Evidence = []Evidence{proof(t, s, id(1), Member{"safe2", Recovery, ""})}
	a, err = h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	if slices.Contains(a.Recipients(), "safe1") {
		t.Fatal("former custodian retained")
	}
	for _, change := range []Member{{"env2", Writer, public(3)}, {"env1", Writer, public(4)}} {
		d = directory(2, 1, north, south)
		if change.Recipient == "env2" {
			d.Members[1] = change
		} else {
			d.Members[0] = change
		}
		r = reviewed(d)
		_, err = h.Approve(ctx, r.Parent, r, now, s)
		rejected(t, err)
		r.Evidence = []Evidence{proof(t, s, id(1), change)}
		_, err = h.Approve(ctx, r.Parent, r, now, s)
		must(t, err)
	}
	demoted := directory(2, 1, Member{"env1", Reader, ""}, south)
	r = reviewed(demoted)
	_, err = h.Approve(ctx, r.Parent, r, now, nil)
	must(t, err)
	h = audit(t, trust(), v, d1, demoted)
	r = reviewed(directory(3, 1, north, south))
	if _, err := h.Approve(ctx, r.Parent, r, now, nil); err != ErrHistory {
		t.Fatal("writer grant resurrected")
	}
}
