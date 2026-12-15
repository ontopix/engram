//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"os"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func TestSpillBudgetAndIsolation(t *testing.T) {
	dir := replayDir(t)
	p := pageFiles{dir: dir, remaining: 12}
	defer p.close()
	line := []outergit.Entry{
		{Envelope: outergit.Envelope{Payloads: map[string][]byte{part(0): []byte("first"), part(1): []byte("part")}}},
		{Envelope: outergit.Envelope{Payloads: map[string][]byte{part(0): []byte("end")}}},
	}
	replayOK(t, p.retain(line))
	first := line[0].Payloads[part(0)]
	if !bytes.Equal(first[:cap(first)], []byte("firstpart")) || !bytes.Equal(line[1].Payloads[part(0)], []byte("end")) || p.remaining != 0 {
		t.Fatal("packet boundary")
	}
	if err := p.retain(line); err != outergit.ErrLimit {
		t.Fatal("scratch allowance reset", err)
	}
	files, err := os.ReadDir(dir)
	replayOK(t, err)
	if len(files) != 0 {
		t.Fatal("spilled files retain names")
	}
}
