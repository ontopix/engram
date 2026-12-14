// Command reader returns bounded, untrusted evidence from one isolated export.
// Its caller owns authorization, version selection and any publication receipt.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
)

type options struct {
	dir, store, commit        string
	path, on                  string
	terms                     []string
	limit, budget             int
	diagnostics, atlasSources bool
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	var query, reformulation string
	f := flag.NewFlagSet("reader", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.dir, "dir", "", "isolated, immutable snapshot directory (required)")
	f.StringVar(&o.store, "store", "", "authorized store identifier (required)")
	f.StringVar(&o.commit, "commit", "", "full SHA supplied by host, omit for portable snapshots")
	f.StringVar(&o.path, "path", "", "exact record path, optionally seed a current check")
	f.StringVar(&query, "query", "", "literal search phrase")
	f.StringVar(&reformulation, "reformulation", "", "distinct second search phrase")
	f.Func("term", "additional literal, alias or translation (repeatable)", func(s string) error {
		o.terms = append(o.terms, s)
		return nil
	})
	f.StringVar(&o.on, "on", "", "compare fact intervals on YYYY-MM-DD (does not rewind the snapshot)")
	f.IntVar(&o.limit, "limit", 5, "maximum ranked records")
	f.IntVar(&o.budget, "bytes", 65536, "maximum total raw bytes of maps, pins, schemas and records")
	f.BoolVar(&o.diagnostics, "diagnostics", false, "also review known contracts throughout this snapshot")
	f.BoolVar(&o.atlasSources, "atlas-sources", false, "with -diagnostics, check the fictional Atlas source inventory")
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 || o.dir == "" || strings.TrimSpace(o.store) == "" || o.limit < 1 || o.budget < 1 {
		return o, errors.New("supply -dir and -store, positive limits and no positional arguments")
	}
	if o.commit != "" && (!regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$").MatchString(o.commit) || strings.Trim(o.commit, "0") == "") {
		return o, errors.New("expected a full lower-case commit ID")
	}
	if o.path != "" && (!fs.ValidPath(o.path) || !strings.HasSuffix(o.path, ".md") || strings.Contains(o.path, "\\")) {
		return o, errors.New("expected a store-relative record path ending in .md")
	}
	if o.on != "" {
		if _, err := time.Parse(time.DateOnly, o.on); err != nil {
			return o, errors.New("expected -on YYYY-MM-DD")
		}
	}
	if o.atlasSources && !o.diagnostics {
		return o, errors.New("-atlas-sources needs -diagnostics")
	}
	// Explicit empty shell arguments must never downgrade a current check
	// to an exact read when a seed path is present.
	searchRequested := false
	f.Visit(func(v *flag.Flag) {
		if v.Name == "query" || v.Name == "reformulation" || v.Name == "term" {
			searchRequested = true
		}
	})
	if searchRequested {
		o.terms = append([]string{query, reformulation}, o.terms...)
		seen := map[string]bool{}
		for i, s := range o.terms {
			t := strings.ToLower(strings.Join(strings.Fields(s), " "))
			if t == "" || strings.ContainsAny(s, "\r\n") || seen[t] {
				return o, errors.New("search requires distinct, nonempty single-line -query and -reformulation and distinct extra terms")
			}
			seen[t] = true
			o.terms[i] = strings.ToLower(strings.TrimSpace(s))
		}
	} else if o.path == "" && !o.diagnostics {
		return o, errors.New("choose -path, -query with -reformulation, or -diagnostics")
	}
	return o, nil
}

func load(dir string) (*checker.Snapshot, error) {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("expected an isolated export without .git")
	}
	s, err := checker.CheckFS(dir)
	if err != nil {
		return nil, err
	}
	if s.Validation.Status != checker.StatusComplete || s.Validation.HasErrors() {
		return nil, errors.New("snapshot validation failed, run engram check on the export")
	}
	return s, nil
}

// Length framing keeps names and arbitrary asset bytes unambiguous. This is
// a local identifier of checked file content, never a Git object ID.
func fingerprint(s *checker.Snapshot) string {
	h := sha256.New()
	for _, p := range slices.Sorted(maps.Keys(s.Tree.Files)) {
		data := s.Tree.Files[p].Data
		fmt.Fprintf(h, "%d:%s%d:", len(p), p, len(data))
		h.Write(data)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func run(args []string, stdout, stderr io.Writer) error {
	o, err := parse(args, stderr)
	if err != nil {
		return err
	}
	s, err := load(o.dir)
	if err != nil {
		return err
	}
	out, err := read(s, o)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(out)
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "reader:", err)
		os.Exit(2)
	}
}
