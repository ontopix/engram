//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// A full projection starts a scope. Later encrypted frames may carry
// only changed files and tombstones. Base binds the previous projection
// (including channel, scope and ordinal), never the position of its box.
type projectionDelta struct {
	Channel string
	Number  int
	Scope   string
	Base    string
	Put     map[string][]byte
	Delete  []string
}

func projectionID(channel string, n int, scope string, files map[string][]byte) string {
	data, err := json.Marshal(projection{channel, n, scope, files})
	if err != nil {
		return ""
	}
	defer clear(data)
	return hash(data)
}

// A newly introduced ancestor has no keys for the old layout. Its
// first chapter must be independently decodable, including descendants.
func deltaBase(scope string, scopes []string, previous *image) map[string][]byte {
	if previous == nil {
		return nil
	}
	for _, ancestor := range scopes {
		if ancestor != "" && (ancestor == scope || strings.HasPrefix(scope, ancestor+"/")) && previous.byScope[ancestor] == nil {
			return nil
		}
	}
	return previous.byScope[scope]
}

func encodeProjection(p projection, base map[string][]byte) ([]byte, error) {
	if !validProjection(p.Scope, p.Files) {
		return nil, ErrLimit
	}
	if len(base) == 0 {
		return json.Marshal(p)
	}
	d := projectionDelta{p.Channel, p.Number, p.Scope, projectionID(p.Channel, p.Number-1, p.Scope, base), make(map[string][]byte), []string{}}
	for path, data := range p.Files {
		if old, ok := base[path]; !ok || !bytes.Equal(old, data) {
			d.Put[path] = data
		}
	}
	for path := range base {
		if _, ok := p.Files[path]; !ok {
			d.Delete = append(d.Delete, path)
		}
	}
	slices.Sort(d.Delete)
	return json.Marshal(d)
}

func validProjection(scope string, files map[string][]byte) bool {
	if len(files) == 0 || len(files) > 65536 {
		return false
	}
	left := 64 << 20
	for path, data := range files {
		left -= len(path) + len(data)
		if left < 0 || !strings.HasPrefix(path, scope+"/") || !safeFile(path) {
			return false
		}
	}
	return true
}

func decodeProjection(raw []byte, channel string, n int, scope string, base map[string][]byte) (map[string][]byte, error) {
	var p projection
	if canonical(raw, &p) {
		if p.Channel != channel || p.Number != n || p.Scope != scope || !validProjection(scope, p.Files) {
			return nil, ErrTrust
		}
		return p.Files, nil
	}
	var d projectionDelta
	if n < 2 || len(base) == 0 || !canonical(raw, &d) || d.Channel != channel || d.Number != n || d.Scope != scope ||
		d.Put == nil || d.Delete == nil || len(d.Put) > 65536 || len(d.Delete) > len(base) ||
		d.Base != projectionID(channel, n-1, scope, base) {
		return nil, ErrTrust
	}
	out := maps.Clone(base)
	for i, path := range d.Delete {
		_, ok := base[path]
		_, rewrite := d.Put[path]
		if !ok || rewrite || i > 0 && path <= d.Delete[i-1] {
			return nil, ErrTrust
		}
		delete(out, path)
	}
	for path, data := range d.Put {
		if old, ok := base[path]; ok && bytes.Equal(data, old) {
			return nil, ErrTrust
		}
		out[path] = data
	}
	if !validProjection(scope, out) {
		return nil, ErrTrust
	}
	return out, nil
}
