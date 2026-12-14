//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

type faultImages struct {
	adminjournal.Images
	fault string
}

func (s faultImages) Put(ctx context.Context, key seal, raw []byte) error {
	if s.fault == "put" {
		return private
	}
	if err := s.Images.Put(ctx, key, raw); err != nil {
		return err
	}
	if s.fault == "put-after" {
		return private
	}
	return nil
}

func (s faultImages) Get(ctx context.Context, key seal) ([]byte, error) {
	b, err := s.Images.Get(ctx, key)
	if key.Generation == 2 && s.fault == "torn" && err == nil {
		b[len(b)/2] ^= 1
	}
	return b, err
}

func TestPersistenceFailureIsNetworkSilent(t *testing.T) {
	for _, fault := range []string{"put", "put-after", "torn", "before", "after", "ignored", "lost"} {
		t.Run(fault, func(t *testing.T) {
			f := newFixture(t)
			j := f.open(t)
			f.holds.fault = fault
			j.Images = faultImages{j.Images, fault}
			_, err := j.Prepare(t.Context(), 1, 1, f.r, forbidden(t))
			denied(t, err)
			f.holds.fault = ""
			s := f.state(t)
			if s.Active() != (fault == "after") {
				t.Fatal("wrong winner after ambiguous write")
			}
			if s.Active() {
				f.blocked(t)
				_, err = f.open(t).Prepare(t.Context(), s.Generation, 1, f.r, forbidden(t))
				denied(t, err)
			}
		})
	}
}

func TestMissingEvidenceNeverMeansEmpty(t *testing.T) {
	for _, failure := range []string{"slot", "image", "digest", "data", "branch", "destination", "checkout", "policy", "changed-during-check"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			f.reserve(t)
			ctx := t.Context()
			j := f.open(t)
			switch failure {
			case "slot":
				f.holds.fault = "lost"
			case "image":
				s := f.holds.key
				name := filepath.Join(f.holdDir, fmt.Sprintf("%020d-%x", s.Generation, s.Digest))
				must(t, os.Remove(name))
			case "digest":
				f.holds.key.Digest[0] ^= 1
			case "data":
				f.data.fault = "lost"
			case "branch":
				j.Data.Pin.Branch = "refs/heads/another"
			case "destination":
				j.Data.Pin.Destination = hash("replacement")
			case "checkout":
				j.Data.Pin.Checkout = hash("copy")
			case "policy":
				f.local.Head.Target = hash("proposed")
				f.local.Head.Deadline = f.now + 1
			case "changed-during-check":
				j.Inspect = func(ctx context.Context, p datajournal.Pin) (Local, error) {
					f.holds.fault = "lost"
					return f.inspect(ctx, p)
				}
			}
			_, err := j.Protected().Prepare(ctx, 1, f.ordinary(true), forbidden(t))
			denied(t, err)
			_, err = j.Reconsider(ctx, 2, f.next(), approved)
			denied(t, err)
			_, err = j.Create(ctx)
			denied(t, err)
		})
	}
}

func TestCompetingPreparationsAdmitOnlyOneObserver(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	const n = 5
	var reads atomic.Int32
	var wg sync.WaitGroup
	arrived := make(chan struct{}, n)
	release := make(chan struct{})
	// Even without the required outer serialization, all contenders
	// enter the image store with the same virgin hold generation.
	for i := range n {
		j := f.open(t)
		j.Inspect = func(ctx context.Context, p datajournal.Pin) (Local, error) {
			arrived <- struct{}{}
			<-release
			return f.inspect(ctx, p)
		}
		r := f.r
		r.Decision.ID = short(fmt.Sprint("decision", i))
		r.Attempt = short(fmt.Sprint("attempt", i))
		wg.Go(func() {
			_, err := j.Prepare(ctx, 1, 1, r, func(ctx context.Context, _ datajournal.Pin, req datajournal.Request) (datajournal.Proposal, error) {
				reads.Add(1)
				if s, e := j.Read(ctx); e != nil || s.Hold.Request != req {
					t.Error("observer did not own sealed hold")
				}
				return datajournal.Proposal{}, private
			})
			if err == nil {
				t.Error("unexpected preparation")
			}
		})
	}
	for range n {
		<-arrived
	}
	close(release)
	wg.Wait()
	if reads.Load() != 1 || f.state(t).Generation != 2 {
		t.Fatal("CAS did not select exactly one request")
	}
	f.blocked(t)
}

func TestReviewCASFailureAndStaleGeneration(t *testing.T) {
	f := newFixture(t)
	original := f.reserve(t)
	ctx := t.Context()
	f.holds.fault = "before"
	_, err := f.open(t).Reconsider(ctx, 2, f.next(), approved)
	denied(t, err)
	f.holds.fault = ""
	f.blocked(t)
	s, err := f.open(t).Reconsider(ctx, 2, f.next(), approved)
	must(t, err)
	_, err = original.Bind(ctx, commit("late").String())
	denied(t, err)
	_, err = f.open(t).Reconsider(ctx, 2, f.next(), approved)
	denied(t, err)
	if s.Active() || f.state(t).Generation != 3 {
		t.Fatal("stale operation changed release")
	}
}

func TestPrivateEvidence(t *testing.T) {
	f := newFixture(t)
	token := f.reserve(t)
	s := f.state(t)
	for _, v := range []any{f.open(t), token, s, Review{Old: s.Hold}, f.local} {
		if _, err := json.Marshal(v); err == nil {
			t.Fatal("public encoding of private evidence")
		}
	}
	for _, v := range []any{f.open(t), token, s, s.Hold, Review{Old: s.Hold}, f.local} {
		if strings.Contains(fmt.Sprintf("%+v %#v", v, v), f.r.Decision.ID) {
			t.Fatal("private decision in diagnostics")
		}
	}
}
