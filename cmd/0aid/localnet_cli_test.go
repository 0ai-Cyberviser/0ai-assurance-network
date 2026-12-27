package main

import (
	"path/filepath"
	"testing"
)

func TestLocalnetInitStatusAndVerifyCLI(t *testing.T) {
	home := filepath.Join(t.TempDir(), "localnet-7")
	if err := run([]string{
		"localnet", "init",
		"--home", home,
		"--root", filepath.Join("..", ".."),
		"--validators", "7",
	}); err != nil {
		t.Fatalf("localnet init: %v", err)
	}

	manifest, err := loadLocalnetManifest(home)
	if err != nil {
		t.Fatalf("loadLocalnetManifest: %v", err)
	}
	if manifest.ChainID != "0ai-assurance-1" {
		t.Fatalf("expected chain_id 0ai-assurance-1, got %s", manifest.ChainID)
	}
	if len(manifest.Validators) != 7 {
		t.Fatalf("expected 7 validators, got %d", len(manifest.Validators))
	}
	if manifest.TotalVotingPower != 100 || manifest.QuorumVotingPower != 67 {
		t.Fatalf("expected voting power 100 / quorum 67, got %d / %d", manifest.TotalVotingPower, manifest.QuorumVotingPower)
	}

	if err := run([]string{"localnet", "status", "--home", home, "--offline"}); err != nil {
		t.Fatalf("localnet status --offline: %v", err)
	}
	if err := run([]string{"localnet", "verify", "--home", home}); err != nil {
		t.Fatalf("localnet verify: %v", err)
	}
}
