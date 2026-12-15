// Package controller composes the scoped encrypted CLI. Ordinary Git
// synchronization neither owns nor receives the controller identity.
package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/pubkeys"
	"github.com/ontopix/engram/internal/snapshot"
)

var (
	ErrTrust      = errors.New("encrypted identity or publication could not be authenticated")
	ErrCapability = errors.New("encrypted operation requires supported, verified providers and private storage")
	ErrConflict   = errors.New("encrypted operation blocked by local state, destination or history")
	ErrPending    = errors.New("encrypted operation incomplete; inspect encrypted status before recovery")
	ErrAccess     = errors.New("identity has no applicable key for this operation")
	ErrLimit      = errors.New("encrypted history exceeds the supported resource limit")
)

type Request struct {
	Action, Home, Store, Path, In, Out      string
	Remote, Ref, Pin, RootKey, To, Revision string
	Name, Email, Registry                   string
	NewEmpty, Continue, Abort               bool
	Queue, Drain                            bool
	Watch                                   time.Duration
	Pending, Checkpoint                     bool
	ExpectBackup                            string
}

// QueueStatus describes the accepted branch relative to the sealed local
// checkpoint. No filenames or inner object IDs leave the controller.
type QueueStatus struct {
	State   string `json:"state"`
	Commits *int   `json:"commits"`
	Reason  string `json:"reason,omitempty"`
}

type Result struct {
	Profile        string       `json:"profile"`
	State          string       `json:"state"`
	Recovery       bool         `json:"recovery_required"`
	Fingerprint    string       `json:"fingerprint,omitempty"`
	Pin            string       `json:"pin,omitempty"`
	Keys           *[]string    `json:"keys,omitempty"`
	Queue          *QueueStatus `json:"queue,omitempty"`
	Batches        *int         `json:"batches,omitempty"`
	BackupSHA256   string       `json:"backup_sha256,omitempty"`
	PendingCommits int          `json:"pending_commits,omitempty"`
}

func result(state string) Result { return Result{Profile: outergit.ScopedProfile, State: state} }

func hash(data []byte) string { d := sha256.Sum256(data); return hex.EncodeToString(d[:]) }

func directory(dir string) (string, error) {
	if dir == "." || dir == "" {
		return "", nil
	}
	if !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") {
		return "", ErrConflict
	}
	for _, part := range strings.Split(dir, "/") {
		if strings.HasPrefix(part, ".") {
			return "", ErrConflict
		}
	}
	return dir, nil
}

func parseKeys(t *snapshot.Tree) (*pubkeys.Tree, error) {
	if t == nil || len(t.Issues) > 0 {
		return nil, ErrConflict
	}
	data := make(map[string][]byte)
	for p, f := range t.Files {
		if f.Role == snapshot.RolePubkey {
			data[p] = f.Data
		}
	}
	keys, err := pubkeys.Build(data)
	if err != nil {
		return nil, ErrTrust
	}
	return keys, nil
}

func resolve(req Request) (Result, error) {
	dir, err := directory(req.Path)
	if err != nil {
		return Result{}, err
	}
	source, err := snapshot.OpenFS(req.Store)
	if err != nil {
		return Result{}, ErrConflict
	}
	defer source.Close()
	t, err := snapshot.Load(source)
	if err != nil || dir != "" && !slices.Contains(t.Directories, dir) {
		return Result{}, ErrConflict
	}
	keys, err := parseKeys(t)
	if err != nil {
		return Result{}, err
	}
	out := result("resolved")
	ids := make([]string, 0)
	for _, k := range keys.Effective(dir) {
		ids = append(ids, k.Fingerprint())
	}
	out.Keys = &ids
	return out, nil
}

// Run borrows master for the duration of the request. Public inspection is
// available even where private cryptographic providers are unavailable.
func Run(ctx context.Context, req Request, master []byte) (Result, error) {
	if req.Pending || req.Checkpoint {
		backup, restore := req.Action == "encrypted.backup", req.Action == "encrypted.restore"
		if req.Pending && req.Checkpoint || !backup && !restore || req.Home == "" || req.Path != "" || req.Ref != "" || req.Pin != "" || req.RootKey != "" ||
			req.Revision != "" || req.Name != "" || req.Email != "" || req.NewEmpty || req.Abort || req.Continue || req.Remote != "" || req.Store != "" ||
			backup && (req.Out == "" || req.In != "" || req.To != "" || req.ExpectBackup != "") ||
			restore && (req.In == "" || (req.To != "") != req.Pending || req.Out != "" || len(req.ExpectBackup) != 64 ||
				strings.Trim(req.ExpectBackup, "0123456789abcdef") != "") {
			return Result{}, ErrConflict
		}
	} else if req.ExpectBackup != "" || req.Action == "encrypted.restore" && req.To != "" {
		return Result{}, ErrConflict
	}
	if req.Queue && req.Action != "encrypted.status" ||
		(req.Drain || req.Watch != 0) && (req.Action != "encrypted.sync" || req.NewEmpty || req.Abort || req.Continue) ||
		req.Watch != 0 && (req.Drain || req.Watch < time.Second || req.Watch > 5*time.Minute) {
		return Result{}, ErrConflict
	}
	if req.Action == "encrypted.keys" {
		return resolve(req)
	}
	if len(master) != 32 || ctx.Err() != nil {
		return Result{}, ErrTrust
	}
	return private(ctx, req, master)
}

// KeyApproval can authorize a single captured transition. A key-home
// argument supplies authority independently of the files being reviewed.
type KeyApproval func(context.Context, string, string, string, map[string][]byte, map[string][]byte) error
