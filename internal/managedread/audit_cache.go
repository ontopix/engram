package managedread

// Pin the normative sources implemented by the history checker. A repository
// test verifies their digests. These identify the rules, never evidence of
// the current availability of a commit or its dependencies.
const (
	acceptedAuditCoreRevision     = "2026-12-14"
	acceptedAuditCoreSHA256       = "3caa20fad432d7c41ef03e3a630d31d7d501c8968e86ce3e12775a7fc749a5c0"
	acceptedAuditGitRevision      = "2026-11-11"
	acceptedAuditGitSHA256        = "ae33d291978acf77ce7c6e72d8b9ffe3bccd19a3abb24837b00f56d1d905ee94"
	acceptedAuditRoutinesRevision = "2026-12-09"
	acceptedAuditRoutinesSHA256   = "f10f166d811c7a0c5ca126963c7bef105f008e1c2d22cfaf09fa7695b674a641"

	acceptedAuditRuleSetIdentity = "core/v1@" + acceptedAuditCoreRevision + "@sha256:" + acceptedAuditCoreSHA256 +
		";annex-git/v1@" + acceptedAuditGitRevision + "@sha256:" + acceptedAuditGitSHA256 +
		";annex-routines/v2@" + acceptedAuditRoutinesRevision + "@sha256:" + acceptedAuditRoutinesSHA256
)
