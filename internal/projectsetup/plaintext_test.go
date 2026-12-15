package projectsetup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/acquire"
	"github.com/ontopix/engram/internal/testpath"
	"github.com/ontopix/engram/internal/transport"
)

func TestRunChecksAndAcquiresOneManifest(t *testing.T) {
	plain := testpath.FileURL(filepath.Join(t.TempDir(), "ordinary.git"))
	protected := t.TempDir()
	markEndpoint(t, protected)
	blocked := testpath.FileURL(protected)
	manifest := func(location string) string {
		return fmt.Sprintf("version: 1\nharness: codex\nattachments:\n  - name: primary\n    url: %q\n", location)
	}
	for _, tc := range []struct{ name, loaded, replacement string }{
		{"loaded plain", plain, blocked},
		{"loaded marked", blocked, plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			writeConfig(t, project, manifest(tc.loaded))
			reads, acquisitions := 0, 0
			got, err := Run(t.Context(), Options{
				Project: project,
				ConfigLoader: func(dir string) (*Config, string, error) {
					reads++
					cfg, file, err := LoadConfig(dir)
					// A second load would see the opposite transport decision.
					writeConfig(t, project, manifest(tc.replacement))
					return cfg, file, err
				},
				AcquireClone: func(_ context.Context, url string, opt acquire.Options) (acquire.Result, error) {
					acquisitions++
					if url != plain {
						t.Fatalf("acquired a different source: %s", url)
					}
					if err := os.Mkdir(opt.Destination, 0700); err != nil {
						t.Fatal(err)
					}
					return validAcquisition(opt.Destination, true), nil
				},
			})
			if reads != 1 {
				t.Fatalf("manifest loads = %d", reads)
			}
			if tc.loaded == blocked {
				if !errors.Is(err, transport.ErrPlaintext) || acquisitions != 0 || got.Changed {
					t.Fatalf("marked manifest: %v, calls=%d, changed=%v", err, acquisitions, got.Changed)
				}
			} else if err != nil || acquisitions != 1 || len(got.Attachments) != 1 || got.Attachments[0].URL != plain {
				t.Fatalf("ordinary manifest: %v, calls=%d, result=%#v", err, acquisitions, got)
			}
		})
	}
}

func TestRunRechecksMarkerBeforeEachAcquisition(t *testing.T) {
	project, second := t.TempDir(), t.TempDir()
	writeConfig(t, project, fmt.Sprintf("version: 1\nharness: codex\nattachments:\n  - name: first\n    url: %q\n  - name: second\n    url: %q\n",
		testpath.FileURL(t.TempDir()), testpath.FileURL(second)))
	calls := 0
	got, err := Run(t.Context(), Options{
		Project: project,
		AcquireClone: func(_ context.Context, _ string, opt acquire.Options) (acquire.Result, error) {
			calls++
			if calls > 1 {
				t.Fatal("late marker missed")
			}
			markEndpoint(t, second)
			return validAcquisition(opt.Destination, true), nil
		},
	})
	if !errors.Is(err, transport.ErrPlaintext) || calls != 1 || !got.Changed || len(got.Attachments) != 1 {
		t.Fatalf("expected partial convergence and a transport veto: %v, %#v", err, got)
	}
}

func markEndpoint(t *testing.T, root string) {
	t.Helper()
	git := filepath.Join(root, ".git")
	if err := os.Mkdir(git, 0700); err != nil {
		t.Fatal(err)
	}
	// Even a torn marker must prevent ordinary acquisition.
	if err := os.WriteFile(filepath.Join(git, "engram-encrypted-v1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}
