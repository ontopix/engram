// Command routine-controller is a host-side example. It never writes a store,
// executes a routine program, contacts a remote or sends an actual message.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ontopix/engram/internal/checker"
)

type request struct {
	action, host, checkout, snapshot, machine, routine, stream string
	target
	confirmed                            bool
	localTip, localRef                   string
	commit, observedTip, observedAt      string
	approve, replaces, key               string
	from, until, through, record, sha256 string
}

func main() {
	var r request
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "routine-controller [options] inspect|init|authorize|begin|accepted|published|deliver|reconcile|review|status")
		flag.PrintDefaults()
	}
	flag.StringVar(&r.host, "host", "", "private, empty on initialization, controller directory")
	flag.StringVar(&r.machine, "machine", "", "host-assigned machine ID")
	flag.StringVar(&r.checkout, "checkout", "", "physical managed checkout root")
	flag.StringVar(&r.snapshot, "snapshot", "", "immutable export from the trusted verifier")
	shared := flag.String("shared-json", "", "trusted JSON envelope from shared --refresh --export")
	flag.StringVar(&r.routine, "routine", "", "complete logical routine directory")
	flag.StringVar(&r.stream, "stream", "", "stable host ID of this consolidation and delivery stream")
	flag.StringVar(&r.approve, "approve", "", "independently reviewed binding digest")
	flag.StringVar(&r.replaces, "replaces", "", "current grant digest for an explicit handoff or reauthorization")
	flag.StringVar(&r.key, "key", "", "operation key from begin")
	flag.StringVar(&r.from, "from", "", "inclusive UTC start (RFC3339)")
	flag.StringVar(&r.until, "until", "", "exclusive UTC end requested (RFC3339)")
	flag.StringVar(&r.through, "covered-through", "", "exclusive end of the contiguous proven prefix (RFC3339)")
	flag.StringVar(&r.record, "record", "", "logical output record path")
	flag.StringVar(&r.sha256, "sha256", "", "SHA-256 of exact proposed record bytes")
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	r.action = flag.Arg(0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	var result *response
	var err error
	if r.action != "status" {
		err = r.readPin(*shared)
	}
	if err == nil {
		result, err = execute(ctx, r, time.Now, nil)
	}
	cancel()
	if err != nil {
		json.NewEncoder(os.Stderr).Encode(map[string]string{"action": r.action, "error": err.Error()})
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, "response lost, inspect status before retrying")
		os.Exit(1)
	}
}

// readPin projects the trusted verifier's JSON. Only a fresh, successful
// observation can accompany an export. A cached or partial result is inert.
func (r *request) readPin(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var envelope struct {
		Version int             `json:"version"`
		Command string          `json:"command"`
		Outcome string          `json:"outcome"`
		Exit    *int            `json:"exit_status"`
		Error   json.RawMessage `json:"error"`
		Result  struct {
			target
			Refreshed   bool           `json:"refreshed"`
			Recovery    *bool          `json:"recovery"`
			Observed    string         `json:"observed_tip"`
			At          string         `json:"observed_at"`
			Commit      string         `json:"read_commit"`
			Base        string         `json:"base"`
			LocalRef    string         `json:"local_ref"`
			LocalTip    string         `json:"local_tip"`
			Publication string         `json:"publication"`
			Validation  checker.Result `json:"validation"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	v := envelope.Result
	if envelope.Version != 1 || envelope.Command != "shared" || envelope.Outcome != "ok" ||
		envelope.Exit == nil || *envelope.Exit != 0 || string(envelope.Error) != "null" ||
		!v.Refreshed || v.Recovery == nil || *v.Recovery || !clean(v.Validation) ||
		v.LocalRef == "" || v.LocalTip == "" || v.Base != v.Destination+":"+v.Commit ||
		(v.Publication != "confirmed" && v.Publication != "unconfirmed") {
		return errors.New("need a successful shared refresh without pending recovery")
	}
	r.target, r.commit, r.observedTip, r.observedAt = v.target, v.Commit, v.Observed, v.At
	r.localRef, r.localTip, r.confirmed = v.LocalRef, v.LocalTip, v.Publication == "confirmed"
	return nil
}
