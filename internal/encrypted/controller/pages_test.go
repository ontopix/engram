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

func TestReadOnlyHistorySpill(t *testing.T) {
	dir := replayDir(t)
	p := pageFiles{dir: dir, remaining: 8192}
	defer p.close()
	if historyMemory() == 0 {
		t.Fatal("host memory limit unavailable")
	}
	cleartext := bytes.Repeat([]byte{0, 7, 0, 9}, 1024)
	held, err := p.holdObjects(cleartext)
	replayOK(t, err)
	clear(cleartext)
	if held[1] != 7 || cap(held) != len(held) || p.remaining != 4096 {
		t.Fatal("bad private copy")
	}
	if out, err := p.holdObjects(make([]byte, 4097)); out != nil || err == nil {
		t.Fatal("over budget")
	}
	remote := []outergit.Entry{{Envelope: outergit.Envelope{Payloads: map[string][]byte{part(0): make([]byte, 4096)}}}}
	replayOK(t, p.retain(remote))
	if _, err := p.holdObjects([]byte("X")); err == nil || p.remaining != 0 {
		t.Fatal("separate allowances")
	}
	files, err := os.ReadDir(dir)
	replayOK(t, err)
	if len(files) != 0 {
		t.Fatal("plaintext retained by name")
	}
	p.close()
	if p.mappings != nil {
		t.Fatal("mappings survived cleanup")
	}
}
