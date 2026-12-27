package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdout runs fn while capturing everything written to os.Stdout.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = writer
	fnErr := fn()
	os.Stdout = original
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	return string(data), fnErr
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return root
}

func TestRunNoArgsReturnsUsageError(t *testing.T) {
	err := run(nil)
	if err == nil {
		t.Fatal("expected usage error for empty args")
	}
	if !strings.HasPrefix(err.Error(), "usage: 0aid") {
		t.Fatalf("expected usage error, got %q", err.Error())
	}
}

func TestRunUnknownCommandReturnsUsageError(t *testing.T) {
	err := run([]string{"definitely-not-a-command"})
	if err == nil {
		t.Fatal("expected usage error for unknown command")
	}
	if !strings.HasPrefix(err.Error(), "usage: 0aid") {
		t.Fatalf("expected usage error, got %q", err.Error())
	}
}

func TestRunVersionPrintsVersion(t *testing.T) {
	out, err := captureStdout(t, func() error { return run([]string{"version"}) })
	if err != nil {
		t.Fatalf("version returned error: %v", err)
	}
	if strings.TrimSpace(out) != "0aid "+version {
		t.Fatalf("unexpected version output %q", out)
	}
}

func TestRunModuleMapEmitsJSON(t *testing.T) {
	out, err := captureStdout(t, func() error { return run([]string{"module-map"}) })
	if err != nil {
		t.Fatalf("module-map returned error: %v", err)
	}
	if !strings.HasPrefix(strings.TrimSpace(out), "{") && !strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("module-map output is not JSON: %q", out)
	}
}

func TestRunSignerManifestFromRepoRoot(t *testing.T) {
	root := repoRoot(t)
	out, err := captureStdout(t, func() error {
		return run([]string{"signer-manifest", "-root", root})
	})
	if err != nil {
		t.Fatalf("signer-manifest returned error: %v", err)
	}
	if !strings.Contains(out, "signer_id") {
		t.Fatalf("signer-manifest output missing signer_id: %q", out)
	}
	if strings.Contains(out, "shared_secret") {
		t.Fatal("signer-manifest output must not expose shared_secret values")
	}
}

func TestRunMissingRootReturnsError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	_, err := captureStdout(t, func() error {
		return run([]string{"module-plan", "-root", missing})
	})
	if err == nil {
		t.Fatal("expected error for missing root")
	}
	if !strings.Contains(err.Error(), "no such file or directory") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunUnknownFlagReturnsError(t *testing.T) {
	_, err := captureStdout(t, func() error {
		return run([]string{"module-plan", "-definitely-not-a-flag"})
	})
	if err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestReadJSONFileReportsPathOnParseError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(path, []byte("{bad"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var dest map[string]any
	err := readJSONFile(path, &dest)
	if err == nil {
		t.Fatal("expected parse error")
	}
	if !strings.Contains(err.Error(), "parse "+path) {
		t.Fatalf("parse error should name the file, got %v", err)
	}
}

func TestReadActivationAuditLedgerMissingFileIsEmpty(t *testing.T) {
	ledger, err := readActivationAuditLedger(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("missing ledger should not error, got %v", err)
	}
	if len(ledger.Entries) != 0 {
		t.Fatalf("expected empty ledger, got %d entries", len(ledger.Entries))
	}
}

func TestReadActivationAuditLedgerEmptyFileIsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ledger, err := readActivationAuditLedger(path)
	if err != nil {
		t.Fatalf("empty ledger should not error, got %v", err)
	}
	if len(ledger.Entries) != 0 {
		t.Fatalf("expected empty ledger, got %d entries", len(ledger.Entries))
	}
}

func TestReadActivationAuditExportPackagesRejectsEmptyList(t *testing.T) {
	if _, err := readActivationAuditExportPackages(" , "); err == nil {
		t.Fatal("expected error when no export package paths are given")
	}
}

func TestReadActivationAuditPromotionPackagesRejectsCountMismatch(t *testing.T) {
	_, err := readActivationAuditPromotionPackages("a.json,b.json", "c.json")
	if err == nil {
		t.Fatal("expected error for mismatched promotion/verification path counts")
	}
	if !strings.Contains(err.Error(), "counts must match") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadSignerRotationApprovalsRejectsInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.json")
	if err := os.WriteFile(path, []byte("[1, 2"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := readSignerRotationApprovals(path)
	if err == nil {
		t.Fatal("expected parse error for invalid approvals file")
	}
	if !strings.Contains(err.Error(), "expected approval object, array, or envelope") {
		t.Fatalf("unexpected error: %v", err)
	}
}
