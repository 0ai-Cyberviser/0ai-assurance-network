package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"github.com/0ai-Cyberviser/0ai-assurance-network/internal/chain"
)

func TestNodeKeysAndTxCLIEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "chain-home")
	aliceKey := filepath.Join(tmp, "alice.json")

	// 1. Create a user key and inspect it.
	if err := run([]string{"keys", "new", "--name", "alice", "--out", aliceKey}); err != nil {
		t.Fatalf("keys new: %v", err)
	}
	if err := run([]string{"keys", "show", "--key", aliceKey}); err != nil {
		t.Fatalf("keys show: %v", err)
	}
	alice, err := chain.LoadKeyFile(aliceKey)
	if err != nil {
		t.Fatalf("LoadKeyFile alice: %v", err)
	}

	// 2. Initialize chain from repo configs.
	if err := run([]string{
		"node", "init",
		"--home", home,
		"--root", filepath.Join("..", ".."),
		"--moniker", "validator-1",
	}); err != nil {
		t.Fatalf("node init: %v", err)
	}
	if err := run([]string{"node", "status", "--home", home}); err != nil {
		t.Fatalf("node status (offline): %v", err)
	}

	// 3. Start live RPC node on ephemeral port.
	node, err := chain.OpenNode(home)
	if err != nil {
		t.Fatalf("OpenNode: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- node.Serve(ctx, "127.0.0.1:0", 0, func(addr net.Addr) {
			ready <- "http://" + addr.String()
		})
	}()
	rpcURL := <-ready
	stopped := false
	stopNode := func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		return <-done
	}
	defer func() { _ = stopNode() }()

	proposerKey := filepath.Join(home, "node_key.json")

	// 4. Submit transfer, governance proposal, vote, tally, and assurance attestation via CLI.
	if err := run([]string{
		"tx", "transfer",
		"--key", proposerKey,
		"--to", alice.Address,
		"--amount", "1000000000",
		"--fee", "1000",
		"--memo", "fund alice",
		"--rpc", rpcURL,
		"--commit",
	}); err != nil {
		t.Fatalf("tx transfer: %v", err)
	}

	if err := run([]string{
		"tx", "gov-propose",
		"--key", proposerKey,
		"--title", "Activate Testnet Policy",
		"--description", "Enable Milestone 1 assurance verification",
		"--house", "safety_council",
		"--deposit", "10000000",
		"--rpc", rpcURL,
		"--commit",
	}); err != nil {
		t.Fatalf("tx gov-propose: %v", err)
	}

	if err := run([]string{
		"tx", "gov-vote",
		"--key", proposerKey,
		"--proposal-id", "1",
		"--option", "yes",
		"--rpc", rpcURL,
		"--commit",
	}); err != nil {
		t.Fatalf("tx gov-vote: %v", err)
	}

	if err := run([]string{
		"tx", "gov-tally",
		"--key", proposerKey,
		"--proposal-id", "1",
		"--rpc", rpcURL,
		"--commit",
	}); err != nil {
		t.Fatalf("tx gov-tally: %v", err)
	}

	if err := run([]string{
		"tx", "attest",
		"--key", aliceKey,
		"--id", "att-cli-001",
		"--service", "svc-assurance-router",
		"--release", "v0.1.0",
		"--digest", "sha256:abcdef0123456789",
		"--verdict", "pass",
		"--bond", "25000000",
		"--rpc", rpcURL,
		"--commit",
	}); err != nil {
		t.Fatalf("tx attest: %v", err)
	}

	if err := run([]string{"node", "status", "--rpc", rpcURL}); err != nil {
		t.Fatalf("node status (rpc): %v", err)
	}

	// 5. Stop node and verify entire chain from disk.
	if err := stopNode(); err != nil {
		t.Fatalf("node Serve shutdown: %v", err)
	}

	if err := run([]string{"node", "verify", "--home", home}); err != nil {
		t.Fatalf("node verify: %v", err)
	}

	report, err := chain.VerifyChain(home)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	if report.BlocksVerified != 6 || report.TransactionsTotal != 5 || report.TipHeight != 5 {
		t.Fatalf("unexpected verify report: %+v", report)
	}
}
