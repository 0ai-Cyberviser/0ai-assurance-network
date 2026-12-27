package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repoRoot = "../.."

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	original := os.Stdout
	os.Stdout = writer
	runErr := fn()
	os.Stdout = original
	if err := writer.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	return string(output), runErr
}

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return captureStdout(t, func() error { return run(args) })
}

func mustRunCLI(t *testing.T, args ...string) string {
	t.Helper()
	output, err := runCLI(t, args...)
	if err != nil {
		t.Fatalf("0aid %s failed: %v\n%s", strings.Join(args, " "), err, output)
	}
	return output
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(contents, &decoded); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return decoded
}

func decodeJSONMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, text)
	}
	return decoded
}

func TestSignersCLIEndToEndRotationWorkflow(t *testing.T) {
	dir := t.TempDir()
	root := repoRoot

	receiptPath := filepath.Join(dir, "receipt.json")
	mustRunCLI(t, "signer-rotation-receipt",
		"--root", root,
		"--outgoing-signer-id", "governance-chair-bot",
		"--incoming-signer-id", "governance-chair-bot-v2",
		"--incoming-key-id", "governance-chair-dev-v2",
		"--effective-at", "2026-04-24T00:00:00Z",
		"--out", receiptPath,
	)
	receipt := readJSONMap(t, receiptPath)
	if receipt["receipt_id"] == "" {
		t.Fatalf("receipt missing receipt_id: %v", receipt)
	}

	approvalPaths := []string{}
	for _, item := range [][2]string{
		{"governance-ops", "governance-ops-bot"},
		{"token-house-secretariat", "token-house-secretariat-bot"},
		{"telemetry-ops", "telemetry-ops-bot"},
	} {
		approvalPath := filepath.Join(dir, "approval-"+item[0]+".json")
		mustRunCLI(t, "signer-rotation-approve",
			"--root", root,
			"--receipt", receiptPath,
			"--role", item[0],
			"--signer-id", item[1],
			"--approved-at", "2026-04-23T00:00:00Z",
			"--out", approvalPath,
		)
		approvalPaths = append(approvalPaths, approvalPath)
	}

	finalizedPath := filepath.Join(dir, "finalized.json")
	mustRunCLI(t, "signer-rotation-finalize",
		"--root", root,
		"--receipt", receiptPath,
		"--approvals", strings.Join(approvalPaths, ","),
		"--out", finalizedPath,
	)
	if status := readJSONMap(t, finalizedPath)["status"]; status != "approved" {
		t.Fatalf("unexpected finalized status: %v", status)
	}

	planPath := filepath.Join(dir, "plan.json")
	mustRunCLI(t, "signer-rotation-activate",
		"--root", root,
		"--bundle", finalizedPath,
		"--incoming-shared-secret", "dev-secret-governance-chair-v2",
		"--out", planPath,
	)

	applyPath := filepath.Join(dir, "apply.json")
	policyPath := filepath.Join(dir, "applied-policy.json")
	mustRunCLI(t, "signer-rotation-apply",
		"--root", root,
		"--plan", planPath,
		"--policy-out", policyPath,
		"--out", applyPath,
	)
	if status := readJSONMap(t, applyPath)["status"]; status != "applied" {
		t.Fatalf("unexpected apply status: %v", status)
	}

	verificationPath := filepath.Join(dir, "verification.json")
	mustRunCLI(t, "signer-rotation-verify",
		"--root", root,
		"--plan", planPath,
		"--policy", policyPath,
		"--verified-at", "2026-04-24T00:15:00Z",
		"--signature-id", "verify-cli-1",
		"--out", verificationPath,
	)
	verification := readJSONMap(t, verificationPath)
	if verification["status"] != "verified" {
		t.Fatalf("unexpected verification status: %v", verification["status"])
	}

	ledgerPath := filepath.Join(dir, "ledger.json")
	appendOut := filepath.Join(dir, "append.json")
	mustRunCLI(t, "signer-rotation-ledger-append",
		"--apply", applyPath,
		"--verification", verificationPath,
		"--ledger-out", ledgerPath,
		"--out", appendOut,
	)
	appendResult := readJSONMap(t, appendOut)
	if appendResult["status"] != "appended" {
		t.Fatalf("unexpected append status: %v", appendResult["status"])
	}

	reconcileOut, err := runCLI(t, "signer-rotation-ledger-reconcile",
		"--root", root,
		"--ledger", ledgerPath,
		"--policy", policyPath,
	)
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	reconcile := decodeJSONMap(t, reconcileOut)
	if reconcile["status"] != "consistent" {
		t.Fatalf("unexpected reconcile status: %v issues=%v", reconcile["status"], reconcile["issues"])
	}

	exportPath := filepath.Join(dir, "export.json")
	mustRunCLI(t, "signer-rotation-ledger-export",
		"--root", root,
		"--ledger", ledgerPath,
		"--policy", policyPath,
		"--out", exportPath,
	)

	verifyExportOut, err := runCLI(t, "signer-rotation-ledger-verify-export", "--export", exportPath)
	if err != nil {
		t.Fatalf("verify export failed: %v\n%s", err, verifyExportOut)
	}
	verifyExport := decodeJSONMap(t, verifyExportOut)
	if verifyExport["status"] != "consistent" || verifyExport["archive_ready"] != true {
		t.Fatalf("unexpected export verification: %v", verifyExport)
	}

	indexPath := filepath.Join(dir, "index.json")
	mustRunCLI(t, "signer-rotation-ledger-archive-index", "--exports", exportPath, "--out", indexPath)

	promotionPath := filepath.Join(dir, "promotion.json")
	receiptOut := filepath.Join(dir, "promotion-receipt.json")
	attestationOut := filepath.Join(dir, "attestation.json")
	mustRunCLI(t, "signer-rotation-ledger-promote",
		"--export", exportPath,
		"--verify", writeVerifyReport(t, dir, verifyExportOut),
		"--index", indexPath,
		"--promoted-at", "2026-04-24T01:00:00Z",
		"--promoted-by", "cli-test",
		"--receipt-out", receiptOut,
		"--attestation-out", attestationOut,
		"--out", promotionPath,
	)
	if status := readJSONMap(t, promotionPath)["status"]; status != "promoted" {
		t.Fatalf("unexpected promotion status: %v", status)
	}

	promotionVerifyPath := filepath.Join(dir, "promotion-verify.json")
	mustRunCLI(t, "signer-rotation-ledger-verify-promotion",
		"--export", exportPath,
		"--verify", filepath.Join(dir, "verify-export.json"),
		"--index", indexPath,
		"--promotion", promotionPath,
		"--verified-at", "2026-04-24T02:00:00Z",
		"--verified-by", "cli-test",
		"--out", promotionVerifyPath,
	)
	if status := readJSONMap(t, promotionVerifyPath)["status"]; status != "verified" {
		t.Fatalf("unexpected promotion verification status: %v", status)
	}

	inventoryPath := filepath.Join(dir, "inventory.json")
	mustRunCLI(t, "signer-rotation-ledger-retained-inventory",
		"--promotions", promotionPath,
		"--verification-receipts", promotionVerifyPath,
		"--out", inventoryPath,
	)
	if status := readJSONMap(t, inventoryPath)["status"]; status != "consistent" {
		t.Fatalf("unexpected inventory status: %v", status)
	}

	continuityOut, err := runCLI(t, "signer-rotation-ledger-continuity-manifest", "--snapshots", inventoryPath)
	if err != nil {
		t.Fatalf("continuity manifest failed: %v\n%s", err, continuityOut)
	}
	if status := decodeJSONMap(t, continuityOut)["status"]; status != "continuous" {
		t.Fatalf("unexpected continuity status: %v", status)
	}
}

func writeVerifyReport(t *testing.T, dir string, contents string) string {
	t.Helper()
	path := filepath.Join(dir, "verify-export.json")
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write verify report: %v", err)
	}
	return path
}

func TestSignersCLIRejectsForgedVerificationSignature(t *testing.T) {
	dir := t.TempDir()
	root := repoRoot

	receiptPath := filepath.Join(dir, "receipt.json")
	mustRunCLI(t, "signer-rotation-receipt",
		"--root", root,
		"--outgoing-signer-id", "governance-chair-bot",
		"--incoming-signer-id", "governance-chair-bot-v2",
		"--incoming-key-id", "governance-chair-dev-v2",
		"--effective-at", "2026-04-24T00:00:00Z",
		"--out", receiptPath,
	)
	approvalPaths := []string{}
	for _, item := range [][2]string{
		{"governance-ops", "governance-ops-bot"},
		{"token-house-secretariat", "token-house-secretariat-bot"},
		{"telemetry-ops", "telemetry-ops-bot"},
	} {
		approvalPath := filepath.Join(dir, "approval-"+item[0]+".json")
		mustRunCLI(t, "signer-rotation-approve",
			"--root", root,
			"--receipt", receiptPath,
			"--role", item[0],
			"--signer-id", item[1],
			"--approved-at", "2026-04-23T00:00:00Z",
			"--out", approvalPath,
		)
		approvalPaths = append(approvalPaths, approvalPath)
	}
	finalizedPath := filepath.Join(dir, "finalized.json")
	mustRunCLI(t, "signer-rotation-finalize", "--root", root, "--receipt", receiptPath, "--approvals", strings.Join(approvalPaths, ","), "--out", finalizedPath)
	planPath := filepath.Join(dir, "plan.json")
	mustRunCLI(t, "signer-rotation-activate", "--root", root, "--bundle", finalizedPath, "--incoming-shared-secret", "dev-secret-governance-chair-v2", "--out", planPath)
	applyPath := filepath.Join(dir, "apply.json")
	policyPath := filepath.Join(dir, "applied-policy.json")
	mustRunCLI(t, "signer-rotation-apply", "--root", root, "--plan", planPath, "--policy-out", policyPath, "--out", applyPath)
	verificationPath := filepath.Join(dir, "verification.json")
	mustRunCLI(t, "signer-rotation-verify", "--root", root, "--plan", planPath, "--policy", policyPath, "--verified-at", "2026-04-24T00:15:00Z", "--out", verificationPath)

	verification := readJSONMap(t, verificationPath)
	signature, _ := verification["signature"].(map[string]any)
	signature["value"] = strings.Repeat("ab", 32)
	writeJSONFile(t, verificationPath, verification)

	_, err := runCLI(t, "signer-rotation-ledger-append", "--apply", applyPath, "--verification", verificationPath)
	if err == nil || !strings.Contains(err.Error(), "verification signature verification failed") {
		t.Fatalf("expected forged verification signature to be rejected, got %v", err)
	}
}

func TestSignersCLIUsageAndErrorPaths(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no args", nil, "usage: 0aid"},
		{"unknown", []string{"not-a-command"}, "usage: 0aid"},
		{"receipt missing outgoing", []string{"signer-rotation-receipt", "--root", repoRoot}, "requires --outgoing-signer-id"},
		{"receipt missing incoming", []string{"signer-rotation-receipt", "--root", repoRoot, "--outgoing-signer-id", "governance-chair-bot"}, "requires --incoming-signer-id"},
		{"receipt missing key", []string{"signer-rotation-receipt", "--root", repoRoot, "--outgoing-signer-id", "governance-chair-bot", "--incoming-signer-id", "governance-chair-bot-v2"}, "requires --incoming-key-id"},
		{"receipt missing effective", []string{"signer-rotation-receipt", "--root", repoRoot, "--outgoing-signer-id", "governance-chair-bot", "--incoming-signer-id", "governance-chair-bot-v2", "--incoming-key-id", "governance-chair-dev-v2"}, "requires --effective-at"},
		{"approve missing receipt", []string{"signer-rotation-approve"}, "requires --receipt"},
		{"approve missing role", []string{"signer-rotation-approve", "--receipt", missing}, "requires --role"},
		{"approve missing signer", []string{"signer-rotation-approve", "--receipt", missing, "--role", "governance-ops"}, "requires --signer-id"},
		{"approve missing approved-at", []string{"signer-rotation-approve", "--receipt", missing, "--role", "governance-ops", "--signer-id", "governance-ops-bot"}, "requires --approved-at"},
		{"finalize missing receipt", []string{"signer-rotation-finalize"}, "requires --receipt"},
		{"finalize missing approvals", []string{"signer-rotation-finalize", "--receipt", missing}, "requires --approvals"},
		{"activate missing bundle", []string{"signer-rotation-activate"}, "requires --bundle"},
		{"activate missing secret", []string{"signer-rotation-activate", "--bundle", missing}, "requires --incoming-shared-secret"},
		{"apply missing plan", []string{"signer-rotation-apply"}, "requires --plan"},
		{"verify missing plan", []string{"signer-rotation-verify"}, "requires --plan"},
		{"verify missing verified-at", []string{"signer-rotation-verify", "--plan", missing}, "requires --verified-at"},
		{"append missing apply", []string{"signer-rotation-ledger-append"}, "requires --apply"},
		{"append missing verification", []string{"signer-rotation-ledger-append", "--apply", missing}, "requires --verification"},
		{"verify export missing export", []string{"signer-rotation-ledger-verify-export"}, "requires --export"},
		{"archive index missing exports", []string{"signer-rotation-ledger-archive-index"}, "requires --exports"},
		{"promote missing export", []string{"signer-rotation-ledger-promote"}, "requires --export"},
		{"verify promotion missing export", []string{"signer-rotation-ledger-verify-promotion"}, "requires --export"},
		{"inventory missing promotions", []string{"signer-rotation-ledger-retained-inventory"}, "requires --promotions"},
		{"continuity missing snapshots", []string{"signer-rotation-ledger-continuity-manifest"}, "requires --snapshots"},
		{"append missing file", []string{"signer-rotation-ledger-append", "--apply", missing, "--verification", missing}, "no such file"},
		{"unknown flag", []string{"signer-manifest", "--nope"}, "flag provided but not defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runCLI(t, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestSignersCLIManifestAndStdoutReceipt(t *testing.T) {
	output, err := runCLI(t, "signer-manifest", "--root", repoRoot)
	if err != nil {
		t.Fatalf("signer-manifest failed: %v", err)
	}
	manifest := decodeJSONMap(t, output)
	if manifest["signer_count"] == nil {
		t.Fatalf("expected signer_count in manifest, got %v", manifest)
	}

	output, err = runCLI(t, "signer-rotation-receipt",
		"--root", repoRoot,
		"--outgoing-signer-id", "governance-chair-bot",
		"--incoming-signer-id", "governance-chair-bot-v2",
		"--incoming-key-id", "governance-chair-dev-v2",
		"--incoming-roles", "governance-chair",
		"--effective-at", "2026-04-24T00:00:00Z",
	)
	if err != nil {
		t.Fatalf("stdout receipt failed: %v", err)
	}
	receipt := decodeJSONMap(t, output)
	if receipt["receipt_id"] == "" {
		t.Fatalf("expected receipt on stdout, got %v", receipt)
	}

	output, err = runCLI(t, "version")
	if err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(output, "0aid ") {
		t.Fatalf("unexpected version output: %q", output)
	}
}

func TestSignersCLIReconcileDefaultsAndMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatalf("write bad json: %v", err)
	}
	_, err := runCLI(t, "signer-rotation-ledger-append", "--apply", bad, "--verification", bad)
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("expected parse error, got %v", err)
	}

	_, err = runCLI(t, "signer-rotation-ledger-reconcile", "--root", dir, "--ledger", filepath.Join(dir, "missing-ledger.json"))
	if err == nil {
		t.Fatalf("expected reconcile against missing project root policy to fail")
	}
}
