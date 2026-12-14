// Package syncstate keeps controller-private, per-clone synchronization
// facts: the operation lock that serializes cooperating engram processes on
// one clone, and the last observation and integration of each remote branch.
//
// Observations are advisory. They let local, network-silent commands report
// how a clone stood against its upstream when it was last observed, and let a
// pull skip the network when it integrated recently. They never authorize
// publication and never replace the live compare-and-swap of a push.
package syncstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	observationsFile    = "observations-v1.json"
	observationsVersion = 1
	maxObservationBytes = 1 << 20
)

// Directory is the controller-private synchronization directory of a clone.
func Directory(commonGitDir string) string {
	return filepath.Join(commonGitDir, "engram", "sync")
}

// OperationLockPath is the clone-wide operation lock. Every cooperating
// engram process that changes the accepted ref, symbolic HEAD, index, or
// worktree, or that synchronizes, holds it for its whole operation.
func OperationLockPath(commonGitDir string) string {
	return filepath.Join(Directory(commonGitDir), "operation.lock")
}

// Key identifies one remote branch by its exact location.
type Key struct {
	URL       string `json:"url"`
	RemoteRef string `json:"remote_ref"`
}

// Observation is what one clone last learned about one remote branch.
// ObservedTip is the remote tip at ObservedAt and is nil when the branch was
// observed absent. IntegratedAt is the last time the clone completed an
// integration of that remote tip, IntegratedTip, into its accepted branch.
type Observation struct {
	Key
	Remote        string  `json:"remote"`
	Branch        string  `json:"branch"`
	ObservedTip   *string `json:"observed_tip"`
	ObservedAt    string  `json:"observed_at"`
	IntegratedTip *string `json:"integrated_tip"`
	IntegratedAt  *string `json:"integrated_at"`
}

// IntegratedObserved reports integration of this observation specifically.
func (o *Observation) IntegratedObserved() bool {
	return o != nil && o.IntegratedAt != nil && o.ObservedTip != nil &&
		o.IntegratedTip != nil && *o.IntegratedTip == *o.ObservedTip
}

type document struct {
	Version      int           `json:"version"`
	Observations []Observation `json:"observations"`
}

// ErrMalformed means the observation file is not a valid version 1 document.
var ErrMalformed = errors.New("synchronization observations are malformed")

// Load returns the observation for key, or nil.
func Load(commonGitDir string, key Key) (*Observation, error) {
	current, err := read(commonGitDir)
	if err != nil {
		return nil, err
	}
	for _, observation := range current.Observations {
		if observation.Key == key {
			copy := observation
			return &copy, nil
		}
	}
	return nil, nil
}

// Update describes one new fact about a remote branch.
type Update struct {
	Key
	Remote string
	Branch string
	// Tip is the observed remote tip, nil when observed absent.
	Tip *string
	// Integrated reports that the clone's accepted branch now contains Tip
	// through a completed pull or synchronization.
	Integrated bool
	At         time.Time
}

// Record stores update. Callers hold the clone's operation lock, so the
// read-modify-replace needs no further serialization; the replacement itself
// is atomic.
func Record(commonGitDir string, update Update) error {
	if update.At.IsZero() {
		update.At = time.Now()
	}
	at := update.At.UTC().Format(time.RFC3339Nano)
	current, err := read(commonGitDir)
	if err != nil && !errors.Is(err, ErrMalformed) {
		return err
	}
	if err != nil {
		// A malformed advisory file is replaced rather than trusted.
		current = document{Version: observationsVersion, Observations: []Observation{}}
	}
	index := -1
	for position, observation := range current.Observations {
		if observation.Key == update.Key {
			index = position
			break
		}
	}
	if index < 0 {
		current.Observations = append(current.Observations, Observation{Key: update.Key})
		index = len(current.Observations) - 1
	}
	observation := &current.Observations[index]
	observation.Remote, observation.Branch = update.Remote, update.Branch
	observation.ObservedTip, observation.ObservedAt = clone(update.Tip), at
	if update.Integrated {
		observation.IntegratedTip, observation.IntegratedAt = clone(update.Tip), &at
	}
	// Keep the last actual integration for offline diagnostics. A newer
	// observation alone must never count as integration of that revision.
	sort.Slice(current.Observations, func(i, j int) bool {
		left, right := current.Observations[i].Key, current.Observations[j].Key
		if left.URL != right.URL {
			return left.URL < right.URL
		}
		return left.RemoteRef < right.RemoteRef
	})
	return write(commonGitDir, current)
}

func clone(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func read(commonGitDir string) (document, error) {
	data, err := os.ReadFile(filepath.Join(Directory(commonGitDir), observationsFile))
	if errors.Is(err, os.ErrNotExist) {
		return document{Version: observationsVersion, Observations: []Observation{}}, nil
	}
	if err != nil {
		return document{}, err
	}
	if len(data) > maxObservationBytes {
		return document{}, fmt.Errorf("%w: file is too large", ErrMalformed)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded document
	if err := decoder.Decode(&decoded); err != nil || decoder.More() || decoded.Version != observationsVersion || decoded.Observations == nil {
		return document{}, ErrMalformed
	}
	for _, observation := range decoded.Observations {
		if observation.URL == "" || observation.RemoteRef == "" {
			return document{}, ErrMalformed
		}
		if _, err := time.Parse(time.RFC3339Nano, observation.ObservedAt); err != nil {
			return document{}, ErrMalformed
		}
		if (observation.IntegratedTip == nil) != (observation.IntegratedAt == nil) {
			return document{}, ErrMalformed
		}
		if observation.IntegratedAt != nil {
			if _, err := time.Parse(time.RFC3339Nano, *observation.IntegratedAt); err != nil {
				return document{}, ErrMalformed
			}
		}
	}
	return decoded, nil
}

func write(commonGitDir string, current document) error {
	directory := Directory(commonGitDir)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".observations-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(append(encoded, '\n')); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(directory, observationsFile))
}
