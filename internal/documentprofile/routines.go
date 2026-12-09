package documentprofile

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ontopix/engram/internal/snapshot"
)

// The routine listing is the generated README region defined by the routine
// declarations annex §8. Like the catalog it is machine-owned and byte-exact.
const (
	RoutinesOpenMarker  = "<!-- engram:routines -->"
	RoutinesCloseMarker = "<!-- /engram:routines -->"
)

var ErrRoutinesMarkerShape = errors.New("routines markers do not form exactly one ordered region")

// RoutineListingEntry is one listable routine of a directory. Name is the
// declaration's name, which equals its routine directory name.
type RoutineListingEntry struct {
	Name        string
	Description string
	Cron        string
}

// GenerateRoutineListing returns the exact machine-owned region for the
// listable routines of one directory. No entries returns nil: a directory
// without a listable routine admits no marker.
func GenerateRoutineListing(entries []RoutineListingEntry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	entries = append([]RoutineListingEntry(nil), entries...)
	names := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !snapshot.ValidTypeSlug(entry.Name) {
			return nil, fmt.Errorf("routine name %q is invalid", entry.Name)
		}
		if _, exists := names[entry.Name]; exists {
			return nil, fmt.Errorf("routine name %q is duplicated", entry.Name)
		}
		names[entry.Name] = struct{}{}
		if err := ValidateDescription(entry.Description); err != nil {
			return nil, fmt.Errorf("routine %q description: %w", entry.Name, err)
		}
		if entry.Cron == "" || strings.Trim(entry.Cron, "0123456789*/,- ") != "" {
			return nil, fmt.Errorf("routine %q cron is outside the closed profile alphabet", entry.Name)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare([]byte(entries[i].Name), []byte(entries[j].Name)) < 0
	})

	var result strings.Builder
	result.WriteString(RoutinesOpenMarker)
	result.WriteByte('\n')
	for _, entry := range entries {
		fmt.Fprintf(&result, "- %s — `%s` UTC — %s\n",
			EscapeCatalogText(entry.Name), entry.Cron, EscapeCatalogText(entry.Description))
	}
	result.WriteString(RoutinesCloseMarker)
	result.WriteByte('\n')
	return []byte(result.String()), nil
}

// DetectRoutineListing scans the routine-listing marker lines byte-exactly,
// with the same whole-line rule as DetectCatalog.
func DetectRoutineListing(body []byte) CatalogDetection {
	return detectRegion(body, RoutinesOpenMarker, RoutinesCloseMarker)
}

// ReplaceRoutineListing replaces an existing, structurally valid routine
// listing and leaves every unrelated body byte untouched. Like ReplaceCatalog
// it does not repair marker grammar.
func ReplaceRoutineListing(body, generated []byte) (result []byte, changed bool, err error) {
	return replaceRegion(DetectRoutineListing(body), body, generated, ErrRoutinesMarkerShape)
}
