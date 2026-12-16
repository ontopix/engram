// Package gitenv isolates local Git plumbing from repository credentials.
package gitenv

import "strings"

// Local copies a caller-supplied environment, dropping Git and Engram
// overlays and every variable named by an HTTPS grant. A grant may occur
// after its secret, and duplicate grants must all be honored for removal.
func Local(environment []string) []string {
	var private map[string]bool
	for _, item := range environment {
		name, value, _ := strings.Cut(item, "=")
		if value != "" && (strings.EqualFold(name, "ENGRAM_HTTPS_TOKEN_ENV") || strings.EqualFold(name, "ENGRAM_HTTPS_PROXY_ENV")) {
			if private == nil {
				private = make(map[string]bool)
			}
			private[strings.ToUpper(value)] = true
		}
	}
	result := make([]string, 0, len(environment)+9)
	for _, item := range environment {
		name, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "ENGRAM_") || private[upper] {
			continue
		}
		result = append(result, item)
	}
	return result
}
