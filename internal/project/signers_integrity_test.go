package project

import (
	"encoding/json"
	"strings"
	"testing"
)

func cloneJSON[T any](t *testing.T, value T) T {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal clone: %v", err)
	}
	var cloned T
	if err := json.Unmarshal(encoded, &cloned); err != nil {
		t.Fatalf("unmarshal clone: %v", err)
	}
	return cloned
}

func integrityFixture(t *testing.T) (Bundle, SignerRotationApplyResult, SignerRotationVerificationReceipt) {
	t.Helper()
	bundle, err := LoadBundle("../..")
	if err != nil {
		t.Fatalf("LoadBundle failed: %v", err)
	}
	return bundle, mustSignerRotationApplyResult(t, bundle), mustSignerRotationVerificationReceipt(t, bundle)
}

func appendReceipt(applyResult SignerRotationApplyResult, verification SignerRotationVerificationReceipt) error {
	_, err := SignerRotationActivationAuditAppend(SignerRotationActivationAuditAppendRequest{
		ApplyResult:         applyResult,
		VerificationReceipt: verification,
	})
	return err
}

func TestIntegrityValidReceiptAppendsAndReconciles(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)
	result, err := SignerRotationActivationAuditAppend(SignerRotationActivationAuditAppendRequest{
		ApplyResult:         applyResult,
		VerificationReceipt: verification,
	})
	if err != nil {
		t.Fatalf("valid receipt rejected: %v", err)
	}
	if result.AppendedEntry.Signature.Value != verification.Signature.Value {
		t.Fatalf("ledger entry did not retain the verification signature")
	}
	report, err := SignerRotationActivationAuditReconcile(SignerRotationActivationAuditReconcileRequest{
		Ledger:     result.Ledger,
		Policy:     applyResult.AppliedPolicy,
		PolicyPath: applyResult.PolicyPath,
	})
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if report.Status != "consistent" || len(report.Issues) != 0 {
		t.Fatalf("expected consistent reconciliation, got status=%s issues=%v", report.Status, report.Issues)
	}
}

func TestIntegrityAppendRejectsForgedTamperedAndTruncatedSignatures(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)
	original := verification.Signature.Value

	cases := map[string]string{
		"forged":    strings.Repeat("ab", 32),
		"truncated": original[:len(original)-2],
		"empty-hex": "",
		"flipped":   flipHex(original),
		"uppercase": strings.ToUpper(original),
		"extended":  original + "00",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			tampered := cloneJSON(t, verification)
			tampered.Signature.Value = value
			err := appendReceipt(applyResult, tampered)
			if err == nil {
				t.Fatalf("expected %s signature to be rejected", name)
			}
			if value == "" {
				if !strings.Contains(err.Error(), "signature must be set") {
					t.Fatalf("unexpected error for empty signature: %v", err)
				}
				return
			}
			if !strings.Contains(err.Error(), "verification signature verification failed") {
				t.Fatalf("unexpected error for %s signature: %v", name, err)
			}
		})
	}
}

func flipHex(value string) string {
	if value == "" {
		return "0"
	}
	replacement := byte('0')
	if value[0] == '0' {
		replacement = '1'
	}
	return string(replacement) + value[1:]
}

func TestIntegrityAppendRejectsModifiedReceiptPayload(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)

	t.Run("signature id is not covered by hmac but stays accepted when non-empty", func(t *testing.T) {
		// signature_id is metadata outside the signed message; changing it must not
		// be confused with a payload forgery, and a valid HMAC still verifies.
		tampered := cloneJSON(t, verification)
		tampered.Signature.SignatureID = "verify-renamed"
		if err := appendReceipt(applyResult, tampered); err != nil {
			t.Fatalf("renaming signature_id should not invalidate a genuine HMAC: %v", err)
		}
	})

	t.Run("signed at drift", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.Signature.SignedAt = "2026-04-24T00:16:00Z"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "signed_at must equal verified_at") {
			t.Fatalf("expected signed_at mismatch, got %v", err)
		}
	})

	t.Run("expires at drift", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.Signature.ExpiresAt = "2026-04-26T00:15:00Z"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "expires_at mismatch") {
			t.Fatalf("expected expires_at mismatch, got %v", err)
		}
	})

	t.Run("format drift", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.Signature.Format = "plaintext"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "signature format mismatch") {
			t.Fatalf("expected signature format mismatch, got %v", err)
		}
	})

	t.Run("actor drift", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.ActorID = "op-someone-else"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "actor_id mismatch") {
			t.Fatalf("expected actor_id mismatch, got %v", err)
		}
	})

	t.Run("verified at drift", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.VerifiedAt = "2026-04-24T00:20:00Z"
		tampered.Signature.SignedAt = "2026-04-24T00:20:00Z"
		err := appendReceipt(applyResult, tampered)
		if err == nil {
			t.Fatalf("expected verified_at tampering to be rejected")
		}
	})

	t.Run("unknown signer", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.SignerID = "not-a-policy-signer"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "is not present in the applied checkpoint signer policy") {
			t.Fatalf("expected missing signer rejection, got %v", err)
		}
	})

	t.Run("wrong key id", func(t *testing.T) {
		tampered := cloneJSON(t, verification)
		tampered.KeyID = "wrong-key-id"
		err := appendReceipt(applyResult, tampered)
		if err == nil || !strings.Contains(err.Error(), "key_id mismatch") {
			t.Fatalf("expected key_id mismatch, got %v", err)
		}
	})
}

func TestIntegrityAppendRejectsWrongPolicyKey(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)

	tamperedApply := cloneJSON(t, applyResult)
	changed := false
	for idx := range tamperedApply.AppliedPolicy.Signers {
		if tamperedApply.AppliedPolicy.Signers[idx].SignerID == verification.SignerID {
			tamperedApply.AppliedPolicy.Signers[idx].SharedSecret = "wrong-shared-secret"
			changed = true
		}
	}
	if !changed {
		t.Fatalf("verification signer %s not found in applied policy", verification.SignerID)
	}
	newDigest, err := checkpointSignerPolicyDigest(tamperedApply.AppliedPolicy)
	if err != nil {
		t.Fatalf("digest failed: %v", err)
	}
	tamperedApply.AppliedPolicyDigest = newDigest
	tamperedVerification := cloneJSON(t, verification)
	tamperedVerification.PolicyDigest = newDigest

	err = appendReceipt(tamperedApply, tamperedVerification)
	if err == nil || !strings.Contains(err.Error(), "verification signature verification failed") {
		t.Fatalf("expected wrong-key receipt to be rejected, got %v", err)
	}
}

func TestIntegrityAppendRejectsAppliedPolicyDigestDrift(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)
	tamperedApply := cloneJSON(t, applyResult)
	for idx := range tamperedApply.AppliedPolicy.Signers {
		if tamperedApply.AppliedPolicy.Signers[idx].SignerID == verification.SignerID {
			tamperedApply.AppliedPolicy.Signers[idx].SharedSecret = "swapped-secret"
		}
	}
	err := appendReceipt(tamperedApply, verification)
	if err == nil || !strings.Contains(err.Error(), "applied policy digest does not match applied policy") {
		t.Fatalf("expected applied policy digest drift rejection, got %v", err)
	}
}

func TestIntegrityAppendRejectsWhitespaceSecret(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)
	tamperedApply := cloneJSON(t, applyResult)
	for idx := range tamperedApply.AppliedPolicy.Signers {
		if tamperedApply.AppliedPolicy.Signers[idx].SignerID == verification.SignerID {
			tamperedApply.AppliedPolicy.Signers[idx].SharedSecret = "   "
		}
	}
	digest, err := checkpointSignerPolicyDigest(tamperedApply.AppliedPolicy)
	if err != nil {
		t.Fatalf("digest failed: %v", err)
	}
	tamperedApply.AppliedPolicyDigest = digest
	tamperedVerification := cloneJSON(t, verification)
	tamperedVerification.PolicyDigest = digest
	err = appendReceipt(tamperedApply, tamperedVerification)
	if err == nil || !strings.Contains(err.Error(), "shared_secret must be set") {
		t.Fatalf("expected whitespace shared_secret rejection, got %v", err)
	}
}

func TestIntegrityAppendRejectsMissingInputs(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)

	if err := appendReceipt(SignerRotationApplyResult{}, verification); err == nil {
		t.Fatalf("expected empty apply result to be rejected")
	}
	if err := appendReceipt(applyResult, SignerRotationVerificationReceipt{}); err == nil {
		t.Fatalf("expected empty verification receipt to be rejected")
	}

	missingPolicy := cloneJSON(t, applyResult)
	missingPolicy.AppliedPolicy = CheckpointSignerPolicyOutput{}
	if err := appendReceipt(missingPolicy, verification); err == nil || !strings.Contains(err.Error(), "applied policy digest does not match applied policy") {
		t.Fatalf("expected missing applied policy to be rejected, got %v", err)
	}
}

func TestIntegrityReconcileFlagsTamperedLedgerSignature(t *testing.T) {
	bundle, applyResult, _ := integrityFixture(t)
	ledger := mustSignerRotationActivationAuditLedger(t, bundle)

	tampered := cloneJSON(t, ledger)
	tampered.Entries[0].Signature.Value = flipHex(tampered.Entries[0].Signature.Value)
	report, err := SignerRotationActivationAuditReconcile(SignerRotationActivationAuditReconcileRequest{
		Ledger:     tampered,
		Policy:     applyResult.AppliedPolicy,
		PolicyPath: tampered.PolicyPath,
	})
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if report.Status != "invalid" {
		t.Fatalf("expected invalid reconciliation for tampered signature, got %s issues=%v", report.Status, report.Issues)
	}
	if !issuesContain(report.Issues, "verification signature mismatch") {
		t.Fatalf("expected signature mismatch issue, got %v", report.Issues)
	}
}

func TestIntegrityReconcileFlagsMissingLedgerSignature(t *testing.T) {
	bundle, applyResult, _ := integrityFixture(t)
	ledger := mustSignerRotationActivationAuditLedger(t, bundle)
	tampered := cloneJSON(t, ledger)
	tampered.Entries[0].Signature.Value = " "
	report, err := SignerRotationActivationAuditReconcile(SignerRotationActivationAuditReconcileRequest{
		Ledger:     tampered,
		Policy:     applyResult.AppliedPolicy,
		PolicyPath: tampered.PolicyPath,
	})
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if report.Status != "invalid" || !issuesContain(report.Issues, "signature metadata is missing") {
		t.Fatalf("expected missing signature to be invalid, got status=%s issues=%v", report.Status, report.Issues)
	}
}

func TestIntegrityReconcileFlagsTamperedLedgerPayload(t *testing.T) {
	bundle, applyResult, _ := integrityFixture(t)
	ledger := mustSignerRotationActivationAuditLedger(t, bundle)
	tampered := cloneJSON(t, ledger)
	tampered.Entries[0].ActivationPlanDigest = strings.Repeat("cd", 32)
	report, err := SignerRotationActivationAuditReconcile(SignerRotationActivationAuditReconcileRequest{
		Ledger:     tampered,
		Policy:     applyResult.AppliedPolicy,
		PolicyPath: tampered.PolicyPath,
	})
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if report.Status != "invalid" || !issuesContain(report.Issues, "verification signature mismatch") {
		t.Fatalf("expected tampered ledger payload to be invalid, got status=%s issues=%v", report.Status, report.Issues)
	}
}

func TestIntegrityVerifyExportFlagsTamperedLedgerSignature(t *testing.T) {
	bundle, _, _ := integrityFixture(t)
	pkg := mustRotatedSignerRotationActivationAuditExportPackage(t, bundle)
	pkg.Ledger.Entries[0].Signature.Value = flipHex(pkg.Ledger.Entries[0].Signature.Value)
	report, err := SignerRotationActivationAuditVerifyExport(SignerRotationActivationAuditExportVerificationRequest{
		ExportPackage: pkg,
	})
	if err != nil {
		t.Fatalf("verify export failed: %v", err)
	}
	if report.Status != "invalid" || report.ArchiveReady {
		t.Fatalf("expected tampered export to be invalid and not archive-ready, got status=%s ready=%v issues=%v", report.Status, report.ArchiveReady, report.VerificationIssues)
	}
}

func TestIntegrityAppendRejectsTamperedExistingEntryForSamePolicy(t *testing.T) {
	_, applyResult, verification := integrityFixture(t)
	existingEntry := activationAuditEntry(applyResult, verification)
	existingEntry.ReceiptID = "rotation-prior-receipt"
	existingEntry.TargetPolicyVersion = "checkpoint-signers-prior"
	existingEntry.Signature.SignatureID = "prior-signature"
	existingEntry.EffectiveAt = "2026-04-23T00:00:00Z"
	existingEntry.VerifiedAt = "2026-04-23T00:10:00Z"
	existingEntry.Signature.SignedAt = existingEntry.VerifiedAt
	existingEntry.Signature.Value = "tampered-prior-signature"

	_, err := SignerRotationActivationAuditAppend(SignerRotationActivationAuditAppendRequest{
		ApplyResult:         applyResult,
		VerificationReceipt: verification,
		ExistingLedger: SignerRotationActivationAuditLedger{
			Version:    "1.0.0",
			Status:     "active",
			ChainID:    applyResult.ChainID,
			PolicyPath: applyResult.PolicyPath,
			EntryCount: 1,
			Entries:    []SignerRotationActivationAuditEntry{existingEntry},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "activation audit ledger entry rotation-prior-receipt") {
		t.Fatalf("expected tampered existing entry for the same policy to be rejected, got %v", err)
	}
}

func issuesContain(issues []string, needle string) bool {
	for _, issue := range issues {
		if strings.Contains(issue, needle) {
			return true
		}
	}
	return false
}
