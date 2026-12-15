//go:build !ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package localrepo

const laboratory = false
