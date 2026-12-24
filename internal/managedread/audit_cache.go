package managedread

// Pin the normative sources implemented by the history checker. A repository
// test verifies their digests. These identify the rules, never evidence of
// the current availability of a commit or its dependencies.
const (
	acceptedAuditCoreRevision     = "2026-12-15"
	acceptedAuditCoreSHA256       = "be3fa35fcad7380dabb1df963473d6c9b830b26db830642a5c67fa58b1667f97"
	acceptedAuditGitRevision      = "2026-12-24"
	acceptedAuditGitSHA256        = "ec9f988564d4d49238c8d243024d2c9e95bc21bdb6391f106790b972920d6b04"
	acceptedAuditRoutinesRevision = "2026-12-09"
	acceptedAuditRoutinesSHA256   = "f10f166d811c7a0c5ca126963c7bef105f008e1c2d22cfaf09fa7695b674a641"

	acceptedAuditRuleSetIdentity = "core/v1@" + acceptedAuditCoreRevision + "@sha256:" + acceptedAuditCoreSHA256 +
		";annex-git/v1@" + acceptedAuditGitRevision + "@sha256:" + acceptedAuditGitSHA256 +
		";annex-routines/v2@" + acceptedAuditRoutinesRevision + "@sha256:" + acceptedAuditRoutinesSHA256
)

// AuditRules identifies the semantics of a checked transition. A caller
// reusing a sealed result must independently reestablish its exact inputs.
const AuditRules = acceptedAuditRuleSetIdentity
