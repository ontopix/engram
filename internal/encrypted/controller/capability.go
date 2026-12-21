package controller

import "errors"

// Keep the command's public failure kind, but identify which capability
// was being used. Never include a path, argument, identifier or child error.
type capabilityFailure string

const (
	capHome         capabilityFailure = "cannot open or lock the private encrypted state of this clone"
	capScratch      capabilityFailure = "cannot create private working storage in the encrypted home"
	capOuterScratch capabilityFailure = "cannot create, verify or clean up private Git working storage"
	capSystemGit    capabilityFailure = "encrypted operations require the trusted system Git"
	capAge          capabilityFailure = "cannot verify or run age and age-keygen"
	capPointPin     capabilityFailure = "invalid Ed25519 helper SHA-256 configuration"
	capPointStart   capabilityFailure = "cannot initialize the Ed25519 helper for the local signing key"
	capPointMembers capabilityFailure = "Ed25519 helper unavailable while checking publication keys"
	capPointRecords capabilityFailure = "Ed25519 helper unavailable while verifying signed records"
	capHistory      capabilityFailure = "cannot prepare Git history in the private bundle workspace"
	capAgeGenerate  capabilityFailure = "cannot generate an age identity for the publication"
	capAgeData      capabilityFailure = "age unavailable while encrypting publication data"
	capAgeRing      capabilityFailure = "age unavailable while encrypting the keyring"
	capLocalCreate  capabilityFailure = "cannot initialize the local Git transport in private storage"
	capLocalOpen    capabilityFailure = "cannot open the local Git transport in private storage"
	capSSH          capabilityFailure = "cannot initialize GitHub SSH transport with the local agent socket and private temporary storage"
	capHTTPS        capabilityFailure = "check GitHub HTTPS credentials and set ENGRAM_HTTPS_TOKEN_ENV to a variable name such as PILOT_TOKEN. Names starting with ENGRAM_ or GIT_ and the name LC_ALL are reserved"
	capProxy        capabilityFailure = "ENGRAM_HTTPS_PROXY_ENV must name a separate variable with an HTTP or HTTPS proxy origin without credentials"
	capTransport    capabilityFailure = "encrypted Git transport unavailable during transfer preparation or verification"
)

func (e capabilityFailure) Error() string { return string(e) }
func (e capabilityFailure) Unwrap() error { return ErrCapability }

// CapabilityMessage extracts only a controller-owned diagnostic. Wrappers
// from OS, Git and provider calls are never safe for public rendering.
func CapabilityMessage(err error) string {
	var detail capabilityFailure
	if errors.As(err, &detail) {
		return detail.Error()
	}
	return ErrCapability.Error()
}
