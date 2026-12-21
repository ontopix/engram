//go:build darwin && arm64 && !ios

// Package receipts implements evidence.Store for the synthetic draft.2
// handover experiment on macOS ARM64 (sections 3.4, 6.3 and 7.1, case W).
// All results are private historical evidence. No operation releases a
// freeze, renews a policy, recovers a ring or grants access.
//
// # Provisioning
//
// Give each participant a separate Journal, physical directory and external
// clonejournal.Anchor slot. Never reuse an acquisition journal's slot.
// Pin the controller identifier, role, exact evidence.Plan and commitments
// to authority and outstanding obligations from independent private records.
// Identifiers for Controller, Authority and Obligations are nonzero lowercase
// SHA-256 hex strings. Authenticate must check the actual records, including
// the independent checkpoint, original mandate, freeze, possible exposure
// and last usable backup. A matching digest alone cannot establish these.
// Host.Trust checks the exact role keys and operation scope. Host.Sign must
// independently restrict signing to authorized evidence. Use the lab's
// labsign.Profile.VerifyEvidence with separately provisioned public pins.
//
// Call Journal.Create once on each side before issuance. Use Journal.Open
// with the same trusted inputs after every restart. Keep the returned
// evidence.Controller intact. The administrator calls Issue and retains the
// signed request in its store. The incoming custodian calls Receive with
// the restricted audit. The administrator calls Record on the signed reply.
// The host supplies the confidential channel and the actual audit of the
// complete lineage, ring and checkpoint. The lab tests simulate this audit.
//
// # Interruption
//
// After a lost response, recover the original bytes with the issuer's
// Controller.Store.Load(ctx, plan.ID). Give the same bytes to the verifier's
// Receive(ctx, plan, request, nil) and use Record again. Identical completion
// is idempotent. Verification keys remain necessary. Signing keys do not.
// After expiry, independently resolve exposure and require restricted renewal
// before live use. An unanswered reservation stays unresolved, even with a
// matching remote head. Retain the freeze and backup. Reconciliation,
// invalidation and replacement authority are outside this package.
//
// Bind can register distinct approved channels in the same controller-wide
// nonce, ID and time domain. The lab accepts one handover per channel and
// local controller, at most 64 channels and a 1 MiB image. There is no
// deletion, substitution, automatic reissue or reset. Each store call has
// a two-minute bound. Host callbacks must honor cancellation and avoid
// reentering the journal. A later clock reading can advance the generation
// even when an operation fails.
//
// # Protection boundary
//
// Use a dedicated, pre-existing 0700 directory on a trusted local volume
// outside repositories, object stores and backup rollbacks. Exclude ACL
// grants, untrusted same-account processes and future Git paths. Files are
// private 0600 plaintext. Never log the packets or store secret material.
// A directory lock serializes users. Publication fully flushes a staged
// image, commits its digest and generation by external compare-and-swap,
// then renames and verifies the file. Only a sealed stage and its exact
// predecessor permit recovery. Any uncertain result requires a fresh open.
//
// The anchor covers the whole receipt journal, including pending exchanges,
// time and commitments to the frozen inventory. The host must protect and
// recover the underlying obligations and other controller state separately.
// Only a never-used slot may report zero. Loss, suspected restoration or
// uncertainty must fail closed. Restoring both the slot and the directory
// coherently can be invisible. Tests model the external owner with synthetic
// seals across processes. They cannot establish independent failure domains,
// reliable time or power-loss durability.
package receipts
