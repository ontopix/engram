package access

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestPrivateTextVectors(t *testing.T) {
	ctx := t.Context()
	d := directory(3, 2, north, south)
	const prefix = "channel 0123456789abcdef0123456789abcdef\nrevision 3\nepoch 2\n"
	const keys = "engram-keyring/v1-draft.2\n" + prefix + "key 1 TEST-EPOCH1\nkey 2 TEST-EPOCH2\n"
	access := "engram-access/v1-draft.2\n" + prefix +
		"recipient epoch2\nexpires 1900\nrecovery safe1\nmembers 2\n" +
		"member env2 reader -\nmember env1 writer " + public(2) + "\n"
	encoded, err := codec.EncodeDirectory(ctx, d)
	must(t, err)
	if string(encoded) != access || d.Members[0] != north {
		t.Fatal("wire order must use fingerprints without changing caller order")
	}
	got, err := codec.ParseDirectory(ctx, d.Scope, encoded)
	must(t, err)
	if !slices.Equal(got.Members, []Member{south, north}) {
		t.Fatal("incorrect member decoding")
	}
	b := []byte(keys)
	r, err := codec.ParseRing(ctx, d.Scope, b)
	must(t, err)
	clear(b)
	if string(r.plaintext()) != keys || !slices.Equal(r.recipients, []string{"epoch1", "epoch2"}) {
		t.Fatal("ring did not preserve the exact ordered identities")
	}
	for _, v := range []any{r, *r, got, north, Review{Proposed: got}} {
		if fmt.Sprintf("%#v %+v %s", v, v, v) != "[redacted] [redacted] [redacted]" {
			t.Fatal("private formatting exposed")
		}
	}
	for _, v := range []any{got, Review{Proposed: got}, Evidence{Response: []byte("synthetic")}, View{Recipient: "env1"}} {
		if b, err := json.Marshal(v); err == nil || len(b) != 0 {
			t.Fatal("implicit export of private evidence")
		}
	}
	j, err := json.Marshal(r)
	must(t, err)
	if string(j) != "{}" {
		t.Fatal("ring exported through JSON")
	}
	owned := r.secrets[0]
	alias := *r
	r.Destroy()
	if alias.valid() {
		t.Fatal("destroyed ring copy still usable")
	}
	if !bytes.Equal(owned, make([]byte, len(owned))) {
		t.Fatal("secret buffer not cleared")
	}
	for _, pair := range [][2]string{
		{"draft.2", "draft.1"}, {"keyring", "access"}, {"channel ", "channel  "}, {"channel ", ""},
		{channel, strings.ToUpper(channel)}, {"revision 3", "revision 03"}, {"revision 3", "revision 4"},
		{"epoch 2", "epoch 1"}, {"key 2", "key 1"}, {"key 1", "key 01"}, {"key 1", "key +1"},
		{"TEST-EPOCH1", "TEST-EPOCH2"}, {"TEST-EPOCH1", "test-EPOCH1"}, {"TEST-EPOCH1", "TEST-UNKNOWN"},
		{"TEST-EPOCH1", "BAD"}, {"TEST-EPOCH1", "TEST-EPOCH1 "}, {"\n", "\r\n"},
		{"key 1 TEST-EPOCH1\n", ""}, {"key 2 TEST-EPOCH2\n", "key 2 TEST-EPOCH2"},
	} {
		bad := strings.Replace(keys, pair[0], pair[1], 1)
		if bad == keys {
			t.Fatal("bad test mutation")
		}
		r, err := codec.ParseRing(ctx, d.Scope, []byte(bad))
		rejected(t, err)
		if r != nil {
			t.Fatal("partial keyring")
		}
	}
	for _, pair := range [][2]string{
		{"draft.2", "draft.1"}, {"revision 3", "revision 03"}, {"epoch 2", "epoch 3"},
		{"expires 1900", "expires +1"}, {"expires 1900", "expires 9223372036854775808"},
		{"expires 1900", "expires 00"}, {"recovery safe1", "recovery env1"},
		{"members 2", "members 1"}, {"members 2", "members 257"}, {"members 2", "members 02"},
		{"recipient epoch2", "recipient safe1"}, {"recipient epoch2", "recipient env2"},
		{"env2 reader", "env1 reader"}, {"env2 reader", "env2 recovery"}, {"env2 reader", "ENV2 reader"},
		{"env2 reader", "env2  reader"}, {"env2 reader", "env2\treader"}, {"env2 reader", "env2 réader"},
		{"reader -", "reader "}, {"reader -", "reader extra"}, {"reader -", "writer -"},
		{"reader -", "writer " + public(2)}, {public(2), strings.ToUpper(public(2))},
		{public(2), strings.Repeat("0", 64)}, {"member env2 reader -\nmember env1 writer " + public(2),
			"member env1 writer " + public(2) + "\nmember env2 reader -"},
		{"\n", "\n\n"}, {"\n", "\r\n"}, {public(2) + "\n", public(2)},
	} {
		bad := strings.Replace(access, pair[0], pair[1], 1)
		if bad == access {
			t.Fatal("bad test mutation")
		}
		out, err := codec.ParseDirectory(ctx, d.Scope, []byte(bad))
		rejected(t, err)
		if out.Members != nil {
			t.Fatal("partial directory")
		}
	}
	for _, extra := range []string{"\n", "x", "junk\n", "\x00"} {
		_, err := codec.ParseDirectory(ctx, d.Scope, []byte(access+extra))
		rejected(t, err)
		_, err = codec.ParseRing(ctx, d.Scope, []byte(keys+extra))
		rejected(t, err)
	}
}

func TestBoundsCancellationAndMissingCapabilities(t *testing.T) {
	ctx := t.Context()
	d := directory(1, 1, north)
	for _, c := range []Codec{{}, {Age: fixtures{}}, {Signing: fixtures{}}} {
		_, err := c.EncodeDirectory(ctx, d)
		rejected(t, err)
		_, err = c.Genesis(ctx, trust())
		rejected(t, err)
	}
	_, err := (Codec{}).NewRing(ctx, d.Scope, [][]byte{secret("epoch1")})
	rejected(t, err)
	_, err = codec.Genesis(ctx, Trust{Channel: channel, Administrator: root})
	rejected(t, err)
	for _, s := range []Scope{{channel, 0, 0}, {channel, 1, 2}, {channel, 4097, 4097}, {"bad", 1, 1}} {
		_, err := codec.NewRing(ctx, s, nil)
		rejected(t, err)
	}
	_, err = codec.EncodeDirectory(ctx, directory(1, 1, south))
	rejected(t, err)
	for i := 1; i < MaxMembers; i++ {
		d.Members = append(d.Members, Member{fmt.Sprintf("env%d", i+1), Reader, ""})
	}
	_, err = codec.EncodeDirectory(ctx, d)
	must(t, err)
	d.Members = append(d.Members, south)
	_, err = codec.EncodeDirectory(ctx, d)
	rejected(t, err)
	large := make([]byte, MaxControlBytes+1)
	_, err = codec.ParseDirectory(ctx, d.Scope, large)
	rejected(t, err)
	_, err = codec.ParseRing(ctx, d.Scope, large)
	rejected(t, err)
	_, err = codec.NewRing(ctx, d.Scope, [][]byte{large})
	rejected(t, err)
	secrets := make([][]byte, MaxEpochs)
	for i := range secrets {
		secrets[i] = secret(fmt.Sprintf("epoch%d", i+1))
	}
	r, err := codec.NewRing(ctx, Scope{channel, MaxEpochs, MaxEpochs}, secrets)
	must(t, err)
	defer r.Destroy()
	b := r.plaintext()
	if len(b) != r.size || cap(b) != len(b) {
		t.Fatal("ring size preflight")
	}
	parsed, err := codec.ParseRing(ctx, r.scope, b)
	must(t, err)
	parsed.Destroy()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = codec.ParseRing(canceled, r.scope, b)
	rejected(t, err)
}
