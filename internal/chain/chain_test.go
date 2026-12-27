package chain

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCryptoKeysAndMerkle(t *testing.T) {
	kp, err := GenerateKeyPair("alice")
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	if err := ValidateAddress(kp.Address); err != nil {
		t.Fatalf("ValidateAddress: %v", err)
	}
	if AddressFromPubKey(kp.PublicKey) != kp.Address {
		t.Fatalf("address derivation not deterministic")
	}

	keyPath := filepath.Join(t.TempDir(), "alice.json")
	if err := SaveKeyFile(keyPath, kp); err != nil {
		t.Fatalf("SaveKeyFile: %v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected key file perm 0600, got %o", info.Mode().Perm())
	}

	loaded, err := LoadKeyFile(keyPath)
	if err != nil {
		t.Fatalf("LoadKeyFile: %v", err)
	}
	if loaded.Address != kp.Address || loaded.PubKeyHex() != kp.PubKeyHex() {
		t.Fatalf("loaded key does not match saved key")
	}

	// Tampered address in key file must fail validation.
	badKF := kp.ToKeyFile()
	badKF.Address = TreasuryAddress
	raw, _ := json.Marshal(badKF)
	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeyFile(badPath); err == nil {
		t.Fatalf("expected mismatched key file address to fail")
	}

	// Merkle root determinism.
	rEmpty := ComputeMerkleRoot(nil)
	if rEmpty != SHA256Hex(nil) {
		t.Fatalf("unexpected empty merkle root %s", rEmpty)
	}
	hashes := []string{SHA256Hex([]byte("a")), SHA256Hex([]byte("b")), SHA256Hex([]byte("c"))}
	if ComputeMerkleRoot(hashes) != ComputeMerkleRoot(hashes) {
		t.Fatalf("merkle root not deterministic")
	}
	if ComputeMerkleRoot(hashes) == ComputeMerkleRoot(hashes[:2]) {
		t.Fatalf("merkle root should change when tx list changes")
	}
}

func TestBuildGenesisFromProject(t *testing.T) {
	kp, err := GenerateKeyPair("val-1")
	if err != nil {
		t.Fatal(err)
	}
	gen, err := BuildGenesisFromProject(filepath.Join("..", ".."), kp, "validator-1", "", 0)
	if err != nil {
		t.Fatalf("BuildGenesisFromProject: %v", err)
	}
	if gen.ChainID != "0ai-assurance-1" {
		t.Fatalf("expected chain_id 0ai-assurance-1, got %s", gen.ChainID)
	}
	if gen.BaseDenom != "u0aig" {
		t.Fatalf("expected base_denom u0aig, got %s", gen.BaseDenom)
	}
	if gen.ProposalBond != 10_000_000 || gen.MinSelfBond != 500_000_000 || gen.MinAuditorBond != 25_000_000 {
		t.Fatalf("unexpected genesis bonds: %+v", gen)
	}
	if len(gen.Validators) != 1 || gen.Validators[0].ID != "val-1" || gen.Validators[0].VotingPower != 20 {
		t.Fatalf("unexpected genesis validators: %+v", gen.Validators)
	}
}

func TestStateMachineAllTxTypesAndReplayProtection(t *testing.T) {
	proposer, err := GenerateKeyPair("proposer")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := GenerateKeyPair("bob")
	if err != nil {
		t.Fatal(err)
	}

	gen, err := BuildGenesisFromProject("", proposer, "validator-1", "0ai-test-1", 20_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewStateFromGenesis(gen)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	// 1. Transfer to Bob with fee.
	txTransfer, err := NewSignedTx("0ai-test-1", TxTypeTransfer, 0, 1000, TransferPayload{
		To:     bob.Address,
		Amount: 2_000_000_000,
		Memo:   "fund bob",
	}, proposer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyTransaction(txTransfer, 1, now); err != nil {
		t.Fatalf("apply transfer: %v", err)
	}
	if st.Accounts[bob.Address].Balance != 2_000_000_000 {
		t.Fatalf("expected bob balance 2000000000, got %d", st.Accounts[bob.Address].Balance)
	}
	if st.Accounts[TreasuryAddress].Balance != 100_000_001_000 {
		t.Fatalf("expected treasury fee credit, got %d", st.Accounts[TreasuryAddress].Balance)
	}

	// Replay of same nonce must fail.
	if err := st.ApplyTransaction(txTransfer, 1, now); err == nil {
		t.Fatalf("expected replay tx with old nonce to fail")
	}

	// 2. Bob registers as validator val-2.
	txVal, err := NewSignedTx("0ai-test-1", TxTypeValidatorUpdate, 0, 500, ValidatorUpdatePayload{
		ValidatorID: "val-2",
		Moniker:     "validator-2",
		VotingPower: 15,
		SelfBond:    500_000_000,
		Active:      true,
	}, bob)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyTransaction(txVal, 2, now); err != nil {
		t.Fatalf("apply validator_update: %v", err)
	}
	if st.Validators["val-2"] == nil || !st.Validators["val-2"].Active {
		t.Fatalf("val-2 not registered")
	}

	// Unauthorized validator update by proposer on bob's validator must fail.
	txBadVal, err := NewSignedTx("0ai-test-1", TxTypeValidatorUpdate, 1, 0, ValidatorUpdatePayload{
		ValidatorID: "val-2",
		Moniker:     "hijack",
		VotingPower: 99,
		SelfBond:    500_000_000,
		Active:      true,
	}, proposer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyTransaction(txBadVal, 2, now); err == nil {
		t.Fatalf("expected non-owner validator update to fail")
	}

	// 3. Governance proposal -> vote -> tally (PASS).
	txProp, err := NewSignedTx("0ai-test-1", TxTypeGovPropose, 1, 0, GovProposePayload{
		Title:       "Enable Assurance v1",
		Description: "Activate registry and attestation milestone 1",
		Category:    "protocol",
		House:       HouseSafetyCouncil,
		Deposit:     10_000_000,
	}, proposer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyTransaction(txProp, 3, now); err != nil {
		t.Fatalf("apply gov_propose: %v", err)
	}
	if st.Proposals[1] == nil || st.Proposals[1].Status != ProposalStatusVoting {
		t.Fatalf("proposal 1 not created in voting status")
	}

	txVote1, _ := NewSignedTx("0ai-test-1", TxTypeGovVote, 2, 0, GovVotePayload{
		ProposalID: 1,
		Option:     VoteOptionYes,
		House:      HouseSafetyCouncil,
	}, proposer)
	if err := st.ApplyTransaction(txVote1, 3, now); err != nil {
		t.Fatalf("apply gov_vote: %v", err)
	}
	txVote2, _ := NewSignedTx("0ai-test-1", TxTypeGovVote, 1, 0, GovVotePayload{
		ProposalID: 1,
		Option:     VoteOptionNo,
		House:      HouseSafetyCouncil,
	}, bob)
	if err := st.ApplyTransaction(txVote2, 3, now); err != nil {
		t.Fatalf("apply bob gov_vote: %v", err)
	}

	proposerBalBeforeTally := st.Accounts[proposer.Address].Balance
	txTally, _ := NewSignedTx("0ai-test-1", TxTypeGovTally, 3, 0, GovTallyPayload{ProposalID: 1}, proposer)
	if err := st.ApplyTransaction(txTally, 4, now); err != nil {
		t.Fatalf("apply gov_tally: %v", err)
	}
	if st.Proposals[1].Status != ProposalStatusPassed {
		t.Fatalf("expected proposal 1 passed (20 yes vs 15 no), got %s (%+v)", st.Proposals[1].Status, st.Proposals[1].Tally)
	}
	if st.Accounts[proposer.Address].Balance != proposerBalBeforeTally+10_000_000 {
		t.Fatalf("expected deposit refund on passed proposal")
	}

	// 4. Governance proposal -> VETO (deposit slashed to treasury).
	txProp2, _ := NewSignedTx("0ai-test-1", TxTypeGovPropose, 4, 0, GovProposePayload{
		Title:       "Unsafe Shortcut",
		Description: "Skip audits",
		Deposit:     10_000_000,
	}, proposer)
	if err := st.ApplyTransaction(txProp2, 5, now); err != nil {
		t.Fatal(err)
	}
	txVeto, _ := NewSignedTx("0ai-test-1", TxTypeGovVote, 2, 0, GovVotePayload{
		ProposalID: 2,
		Option:     VoteOptionVeto,
	}, bob)
	if err := st.ApplyTransaction(txVeto, 5, now); err != nil {
		t.Fatal(err)
	}
	treasuryBeforeVeto := st.Accounts[TreasuryAddress].Balance
	txTally2, _ := NewSignedTx("0ai-test-1", TxTypeGovTally, 5, 0, GovTallyPayload{ProposalID: 2}, proposer)
	if err := st.ApplyTransaction(txTally2, 6, now); err != nil {
		t.Fatal(err)
	}
	if st.Proposals[2].Status != ProposalStatusVetoed {
		t.Fatalf("expected proposal 2 vetoed, got %s", st.Proposals[2].Status)
	}
	if st.Accounts[TreasuryAddress].Balance != treasuryBeforeVeto+10_000_000 {
		t.Fatalf("expected vetoed deposit routed to treasury")
	}

	// 5. Assurance attestation submission.
	txAtt, _ := NewSignedTx("0ai-test-1", TxTypeAttestationSubmit, 3, 0, AttestationSubmitPayload{
		AttestationID:  "att-001",
		ServiceID:      "svc-model-router",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:deadbeef",
		Verdict:        VerdictPass,
		Notes:          "all safety checks passed",
		Bond:           25_000_000,
	}, bob)
	if err := st.ApplyTransaction(txAtt, 7, now); err != nil {
		t.Fatalf("apply attestation_submit: %v", err)
	}
	if st.Attestations["att-001"] == nil || st.Accounts[bob.Address].Reputation != 1 {
		t.Fatalf("attestation not recorded or reputation not incremented")
	}
	// Duplicate attestation ID must fail.
	txAttDup, _ := NewSignedTx("0ai-test-1", TxTypeAttestationSubmit, 4, 0, AttestationSubmitPayload{
		AttestationID:  "att-001",
		ServiceID:      "svc-model-router",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:deadbeef",
		Verdict:        VerdictPass,
		Bond:           25_000_000,
	}, bob)
	if err := st.ApplyTransaction(txAttDup, 7, now); err == nil {
		t.Fatalf("expected duplicate attestation_id to fail")
	}
}

func TestPersistenceRestartAndTamperDetection(t *testing.T) {
	home := t.TempDir()
	proposer, _ := GenerateKeyPair("val-1")
	alice, _ := GenerateKeyPair("alice")

	gen, err := BuildGenesisFromProject("", proposer, "validator-1", "0ai-persist-1", 10_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := InitStore(home, gen, proposer); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	node, err := OpenNode(home)
	if err != nil {
		t.Fatalf("OpenNode: %v", err)
	}

	tx1, _ := NewSignedTx("0ai-persist-1", TxTypeTransfer, 0, 100, TransferPayload{
		To:     alice.Address,
		Amount: 500_000_000,
		Memo:   "genesis grant",
	}, proposer)
	if _, err := node.SubmitTx(tx1); err != nil {
		t.Fatalf("SubmitTx: %v", err)
	}
	b1, err := node.ProduceBlock(false)
	if err != nil || b1 == nil || b1.Header.Height != 1 {
		t.Fatalf("ProduceBlock 1 failed: %v %+v", err, b1)
	}

	tx2, _ := NewSignedTx("0ai-persist-1", TxTypeAttestationSubmit, 0, 0, AttestationSubmitPayload{
		AttestationID:  "att-persist-1",
		ServiceID:      "svc-guard",
		ReleaseVersion: "1.2.3",
		ArtifactDigest: "sha256:1234",
		Verdict:        VerdictConditional,
		Bond:           25_000_000,
	}, alice)
	if _, err := node.SubmitTx(tx2); err != nil {
		t.Fatalf("SubmitTx alice: %v", err)
	}
	b2, err := node.ProduceBlock(false)
	if err != nil || b2 == nil || b2.Header.Height != 2 {
		t.Fatalf("ProduceBlock 2 failed: %v %+v", err, b2)
	}

	// Reopen from disk and confirm full state & tx index survived restart.
	restarted, err := OpenNode(home)
	if err != nil {
		t.Fatalf("OpenNode after restart: %v", err)
	}
	st, err := restarted.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.Height != 2 || st.AttestationCount != 1 {
		t.Fatalf("unexpected restarted status: %+v", st)
	}
	report, err := VerifyChain(home)
	if err != nil || !report.Valid || report.BlocksVerified != 3 || report.TransactionsTotal != 2 {
		t.Fatalf("VerifyChain failed: %v %+v", err, report)
	}

	// Tamper tests on copies of the chain directory.
	blocksPath := filepath.Join(home, blocksFileName)
	origBlocksRaw, err := os.ReadFile(blocksPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("tampered_tx_payload", func(t *testing.T) {
		dir := cloneChainDir(t, home)
		tampered := strings.Replace(string(origBlocksRaw), "genesis grant", "genesis heist", 1)
		if err := os.WriteFile(filepath.Join(dir, blocksFileName), []byte(tampered), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyChain(dir); err == nil {
			t.Fatalf("expected VerifyChain to reject tampered tx payload")
		}
	})

	t.Run("tampered_block_signature", func(t *testing.T) {
		dir := cloneChainDir(t, home)
		lines := strings.Split(strings.TrimSpace(string(origBlocksRaw)), "\n")
		var blk Block
		if err := json.Unmarshal([]byte(lines[1]), &blk); err != nil {
			t.Fatal(err)
		}
		blk.Signature = strings.Repeat("00", 64)
		mod, _ := CanonicalJSON(blk)
		lines[1] = string(mod)
		if err := os.WriteFile(filepath.Join(dir, blocksFileName), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyChain(dir); err == nil {
			t.Fatalf("expected VerifyChain to reject tampered block signature")
		}
	})

	t.Run("tampered_state_root", func(t *testing.T) {
		dir := cloneChainDir(t, home)
		lines := strings.Split(strings.TrimSpace(string(origBlocksRaw)), "\n")
		var blk Block
		if err := json.Unmarshal([]byte(lines[1]), &blk); err != nil {
			t.Fatal(err)
		}
		blk.Header.StateRoot = ZeroHash
		if err := blk.Sign(proposer); err != nil {
			t.Fatal(err)
		}
		mod, _ := CanonicalJSON(blk)
		lines[1] = string(mod)
		if err := os.WriteFile(filepath.Join(dir, blocksFileName), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyChain(dir); err == nil {
			t.Fatalf("expected VerifyChain to reject forged state_root even when re-signed")
		}
	})

	t.Run("height_gap", func(t *testing.T) {
		dir := cloneChainDir(t, home)
		lines := strings.Split(strings.TrimSpace(string(origBlocksRaw)), "\n")
		// Drop block 1, leaving block 0 and block 2.
		gapped := lines[0] + "\n" + lines[2] + "\n"
		if err := os.WriteFile(filepath.Join(dir, blocksFileName), []byte(gapped), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyChain(dir); err == nil {
			t.Fatalf("expected VerifyChain to reject height gap")
		}
	})
}

func TestHTTPRPCAndServeGracefulShutdown(t *testing.T) {
	home := t.TempDir()
	proposer, _ := GenerateKeyPair("val-1")
	recipient, _ := GenerateKeyPair("recipient")

	gen, _ := BuildGenesisFromProject("", proposer, "validator-1", "0ai-rpc-1", 10_000_000_000)
	if _, _, _, err := InitStore(home, gen, proposer); err != nil {
		t.Fatal(err)
	}
	node, err := OpenNode(home)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(node.HTTPHandler())
	defer ts.Close()

	// Health & status
	resp, err := http.Get(ts.URL + "/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health failed: %v %v", err, resp)
	}
	resp.Body.Close()

	// Submit signed transfer with commit=true
	tx, _ := NewSignedTx("0ai-rpc-1", TxTypeTransfer, 0, 50, TransferPayload{
		To:     recipient.Address,
		Amount: 100_000_000,
	}, proposer)
	body, _ := json.Marshal(tx)
	resp, err = http.Post(ts.URL+"/tx?commit=true", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /tx?commit=true failed: %v status=%d", err, resp.StatusCode)
	}
	resp.Body.Close()

	// Lookup tx, blocks, block, state, account, validators, gov/proposals, attestations, verify
	for _, path := range []string{
		"/status",
		"/blocks?limit=10&offset=0",
		"/block?height=1",
		"/block/latest",
		"/state",
		"/account?address=" + recipient.Address,
		"/validators",
		"/gov/proposals",
		"/attestations",
		"/tx?hash=" + tx.Hash,
		"/verify",
	} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s error: %v", path, err)
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, r.StatusCode)
		}
		r.Body.Close()
	}

	// Unknown tx returns 404
	r404, err := http.Get(ts.URL + "/tx?hash=deadbeef")
	if err != nil || r404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown tx, got %v %d", err, r404.StatusCode)
	}
	r404.Body.Close()

	// Serve with graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- node.Serve(ctx, "127.0.0.1:0", 50*time.Millisecond, func(addr net.Addr) {
			ready <- addr.String()
		})
	}()
	addr := <-ready
	rLive, err := http.Get("http://" + addr + "/status")
	if err != nil || rLive.StatusCode != http.StatusOK {
		t.Fatalf("live Serve /status failed: %v", err)
	}
	rLive.Body.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve shutdown returned error: %v", err)
	}
}

func cloneChainDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}
