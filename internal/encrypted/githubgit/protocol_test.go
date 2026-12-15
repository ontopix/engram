//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

const privateText = "synthetic-private-diagnostic"

// A local peer with a prescribed transcript. In the successful cases it
// requires the exact request before returning the corresponding response.
func TestScriptedPeer(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_GITHUB_PEER") != "1" {
		return
	}
	decode := func(key string) []byte {
		p, err := hex.DecodeString(os.Getenv(key))
		if err != nil {
			os.Exit(2)
		}
		return p
	}
	os.Stdout.Write(decode("AD"))
	want := decode("WANT")
	got := make([]byte, len(want))
	if _, err := io.ReadFull(os.Stdin, got); err != nil || !bytes.Equal(got, want) {
		os.Exit(3)
	}
	os.Stdout.Write(decode("REPLY"))
	switch os.Getenv("MODE") {
	case "error":
		os.Exit(1)
	case "diagnostic":
		os.Stderr.WriteString(privateText)
	case "stall":
		time.Sleep(10 * time.Second)
	}
	os.Exit(0)
}

func peer(ctx context.Context, ad, want, reply, mode string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestScriptedPeer$")
	cmd.Env = []string{"ENGRAM_TEST_GITHUB_PEER=1", "AD=" + hex.EncodeToString([]byte(ad)), "WANT=" + hex.EncodeToString([]byte(want)), "REPLY=" + hex.EncodeToString([]byte(reply)), "MODE=" + mode, "GORACE=atexit_sleep_ms=0"}
	return cmd
}

func TestEmptyRequiresEvidence(t *testing.T) {
	empty := pkt(zeroID+" capabilities^{}\x00 report-status object-format=sha1") + "0000"
	for _, tc := range []struct{ name, upload, receive, mode string }{
		{"silence", "", empty, ""},
		{"error packet", pkt("ERR " + privateText), empty, ""},
		{"missing receive", "0000", "", ""},
		{"flush only", "0000", "0000", ""},
		{"truncated", "0000", strings.TrimSuffix(empty, "0000"), ""},
		{"wrong format", "0000", pkt(zeroID+" capabilities^{}\x00report-status object-format=sha256") + "0000", ""},
		{"no status", "0000", pkt(zeroID+" capabilities^{}\x00quiet") + "0000", ""},
		{"occupied on write", "0000", pkt(strings.Repeat("a", 40)+" "+binding().Ref+"\x00report-status") + "0000", ""},
		{"extra packet", "0000", empty + "0000", ""},
		{"nonzero after flush", "0000", empty, "error"},
		{"redirect diagnostic", "0000", empty, "diagnostic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &transport{binding: binding()}
			tr.creation.Store(true)
			tr.command = func(ctx context.Context, verb string) (*exec.Cmd, error) {
				ad, mode := tc.receive, tc.mode
				if verb == "upload-pack" {
					ad, mode = tc.upload, ""
				}
				want := ""
				if strings.HasSuffix(ad, "0000") {
					want = "0000"
				}
				return peer(ctx, ad, want, "", mode), nil
			}
			ad, err := tr.Advertise(t.Context(), binding())
			if err == nil || ad != (outergit.Advertisement{}) || strings.Contains(err.Error(), privateText) {
				t.Fatal("unconfirmed absence or diagnostic leak")
			}
		})
	}
}

func TestClosedAdvertisement(t *testing.T) {
	id := strings.Repeat("b", 40)
	branch := id + " " + binding().Ref
	head := pkt(id + " HEAD\x00symref=HEAD:" + binding().Ref)
	for _, raw := range []string{
		"ffff", "0001", "00fftruncated", "xxxx", "0005\n",
		head + "0000", head + pkt(strings.Repeat("c", 40)+" "+binding().Ref) + "0000",
		pkt(branch+"\x00object-format=sha256") + "0000", pkt(branch+"\x00symref=HEAD:refs/heads/other") + "0000",
		pkt(branch+"\x00ofs-delta") + pkt(branch) + "0000",
		pkt(branch+"\x00ofs-delta") + pkt("shallow "+id) + "0000",
		pkt(zeroID+" "+binding().Ref+"\x00ofs-delta") + "0000",
		pkt(branch+"\x00ofs-delta\x00extra") + "0000",
		pkt(id+" refs/replace/"+id+"\x00feature") + "0000",
	} {
		tr := &transport{binding: binding()}
		if _, err := tr.discover(strings.NewReader(raw), false); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestOneExplicitCommandAndStatus(t *testing.T) {
	u := outergit.Update{Binding: binding(), Expected: strings.Repeat("1", 40), Tip: strings.Repeat("2", 40)}
	pack := []byte("synthetic framed payload")
	ack := pkt("unpack ok") + pkt("ok "+u.Ref) + "0000"
	for _, old := range []string{u.Expected, zeroID} {
		advertised := old + " " + u.Ref
		if old == zeroID {
			u.Expected = ""
			advertised = old + " capabilities^{}"
		}
		ad := pkt(advertised+"\x00 report-status") + "0000"
		want := pkt(old+" "+u.Tip+" "+u.Ref+"\x00 report-status") + "0000" + string(pack)
		for _, reply := range []string{
			ack, "", pkt("unpack ok") + "0000", pkt("unpack ok") + pkt("ng "+u.Ref+" "+privateText) + "0000",
			pkt("unpack ok") + pkt("ok refs/heads/other") + "0000", ack + "0000",
			ack + "000", ack + "0001", ack + "0000x", ack + "00000000", ack + pkt(privateText),
			pkt("unpack ok") + "00000000",
		} {
			tr := &transport{binding: u.Binding, command: func(ctx context.Context, verb string) (*exec.Cmd, error) {
				if verb != "receive-pack" {
					t.Fatal("wrong service")
				}
				return peer(ctx, ad, want, reply, ""), nil
			}}
			p := publication{update: u, pack: pack}
			err := tr.writeRemote(t.Context(), &p)
			success := reply == ack || reply == ack+"0000"
			if !p.attempted || success != (err == nil) || (err != nil && strings.Contains(err.Error(), privateText)) {
				t.Fatal("wrong CAS status", err)
			}
		}
		for _, mode := range []string{"error", "diagnostic"} {
			tr := &transport{binding: u.Binding, command: func(ctx context.Context, _ string) (*exec.Cmd, error) {
				return peer(ctx, ad, want, ack+"0000", mode), nil
			}}
			p := publication{update: u, pack: pack}
			if err := tr.writeRemote(t.Context(), &p); !p.attempted || err == nil {
				t.Fatal("accepted a failed SSH exchange after status", mode)
			}
		}
	}
}

func TestCancelStalledPeer(t *testing.T) {
	tr := &transport{binding: binding(), command: func(ctx context.Context, _ string) (*exec.Cmd, error) {
		return peer(ctx, "", "", "", "stall"), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := tr.Advertise(ctx, binding()); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 3*time.Second {
		t.Fatal("blocked while reading advertisement", err)
	}
}

func TestLostReadbackIsUncertain(t *testing.T) {
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	a := create(t, c)
	receives := 0
	tr.command = func(ctx context.Context, verb string) (*exec.Cmd, error) {
		if verb == "receive-pack" {
			receives++
		} else if receives > 0 {
			return peer(ctx, "", "", "", "error"), nil
		}
		return r.command(ctx, verb)
	}
	g, err := c.Advance(t.Context(), a.Tip, allow, envelope(outergit.Policy, "P1"), envelope(outergit.Data, "D1"))
	if !errors.Is(err, outergit.ErrUncertain) || receives != 1 || !g.Local.Closed || !g.PairAttempted() || g.ExactReadback {
		t.Fatal("ambiguous publication retried or acknowledged", err)
	}
	if tip, err := client(r.transport(false)).Observe(t.Context(), a.Tip); err != nil || tip != g.Tip {
		t.Fatal("independent reconciliation failed", err)
	}
}

func TestShallowNegotiationIsExact(t *testing.T) {
	tip := strings.Repeat("a", 40)
	old := strings.Repeat("b", 40)
	next := strings.Repeat("c", 40)
	q := outergit.Page{Tip: tip, Cursor: next, Shallow: old, Offset: 4, Depth: 2}
	add, remove := pkt("shallow "+next), pkt("unshallow "+old)
	for _, ok := range []string{add + remove + "0000", remove + add + "0000", remove + "0000"} {
		var boundary string
		var request strings.Builder
		err := deepen(strings.NewReader(ok), &request, q, &boundary)
		if err != nil || request.String() != pkt("want "+tip+" no-progress ofs-delta shallow")+pkt("shallow "+old)+pkt("deepen 6")+"0000" {
			t.Fatal("valid deepening", err)
		}
	}
	for _, bad := range []string{remove, add + "0000", add + add + remove + "0000", remove + remove + "0000", pkt("unshallow "+next) + "0000", pkt("shallow "+old) + remove + "0000", pkt("shallow "+zeroID) + remove + "0000", pkt("error "+old) + "0000"} {
		var boundary string
		if err := deepen(strings.NewReader(bad), io.Discard, q, &boundary); err == nil {
			t.Fatal("accepted malformed boundary")
		}
	}
}
