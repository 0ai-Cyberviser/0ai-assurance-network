package chain

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrometheusMetricsEndpointAndDedicatedServer(t *testing.T) {
	home := t.TempDir()
	val, _ := GenerateKeyPair("val-1")
	bob, _ := GenerateKeyPair("bob")
	gen, _ := BuildGenesisFromProject("", val, "validator-1", "0ai-metrics-1", 10_000_000_000)
	if _, _, _, err := InitStore(home, gen, val); err != nil {
		t.Fatal(err)
	}
	node, err := OpenNode(home)
	if err != nil {
		t.Fatal(err)
	}

	tx, _ := NewSignedTx("0ai-metrics-1", TxTypeTransfer, 0, 100, TransferPayload{To: bob.Address, Amount: 1_000_000}, val)
	submitAndCommit(t, node, tx)
	if _, _, err := node.CreateAndSaveSnapshot(); err != nil {
		t.Fatalf("CreateAndSaveSnapshot: %v", err)
	}

	// Verify /metrics on RPC handler
	ts := httptest.NewServer(node.HTTPHandler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/metrics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics failed: %v %v", err, resp)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("unexpected Content-Type: %s", ct)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(bodyBytes)

	requiredMetrics := []string{
		"zeroai_chain_height 1",
		"zeroai_chain_committed_txs_total 1",
		"zeroai_chain_mempool_size 0",
		"zeroai_chain_peers_connected 0",
		"zeroai_chain_validators_active 1",
		"zeroai_chain_voting_power_total 20",
		"zeroai_chain_voting_power_quorum 14",
		"zeroai_chain_treasury_u0aig",
		"zeroai_chain_paused 0",
		"zeroai_chain_services_total 0",
		"zeroai_chain_releases_total 0",
		"zeroai_chain_attestations_total 0",
		"zeroai_chain_proposals_total 0",
		"zeroai_chain_snapshots_total 1",
		"zeroai_chain_uptime_seconds",
	}
	for _, m := range requiredMetrics {
		if !strings.Contains(body, m) {
			t.Fatalf("missing expected metric %q in:\n%s", m, body)
		}
	}

	// Verify dedicated MetricsAddr server via ServeWithOptions
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- node.ServeWithOptions(ctx, ServeOptions{
			RPCAddr:     "127.0.0.1:0",
			MetricsAddr: "127.0.0.1:0",
			OnListen: func(_ net.Addr, _ net.Addr) {
				ready <- struct{}{}
			},
		})
	}()
	<-ready
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeWithOptions shutdown error: %v", err)
	}
}

func TestSnapshotVerificationTamperAndFastStateSyncCatchUp(t *testing.T) {
	home1 := t.TempDir()
	val, _ := GenerateKeyPair("val-1")
	bob, _ := GenerateKeyPair("bob")
	outsider, _ := GenerateKeyPair("outsider")
	chainID := "0ai-snap-1"

	gen, _ := BuildGenesisFromProject("", val, "validator-1", chainID, 20_000_000_000)
	if _, _, _, err := InitStore(home1, gen, val); err != nil {
		t.Fatal(err)
	}
	node1, err := OpenNode(home1)
	if err != nil {
		t.Fatal(err)
	}

	// Commit 3 blocks on node1
	tx1, _ := NewSignedTx(chainID, TxTypeTransfer, 0, 100, TransferPayload{To: bob.Address, Amount: 500_000_000}, val)
	submitAndCommit(t, node1, tx1)
	tx2, _ := NewSignedTx(chainID, TxTypeRegisterService, 1, 0, RegisterServicePayload{ServiceID: "svc-snap", Name: "Snapshot Service"}, val)
	submitAndCommit(t, node1, tx2)
	tx3, _ := NewSignedTx(chainID, TxTypeAttestationSubmit, 0, 0, AttestationSubmitPayload{
		AttestationID:  "att-snap-1",
		ServiceID:      "svc-snap",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:snap1",
		Verdict:        VerdictPass,
		Bond:           25_000_000,
	}, bob)
	submitAndCommit(t, node1, tx3)

	snap, snapPath, err := node1.CreateAndSaveSnapshot()
	if err != nil {
		t.Fatalf("CreateAndSaveSnapshot: %v", err)
	}
	if snap.Height != 3 || snapPath == "" {
		t.Fatalf("unexpected snapshot height %d path %s", snap.Height, snapPath)
	}
	if err := VerifySnapshot(snap, chainID, node1.genesisHash); err != nil {
		t.Fatalf("VerifySnapshot failed on valid snapshot: %v", err)
	}

	// Tamper tests
	t.Run("modified_state_balance", func(t *testing.T) {
		bad := snap
		bad.State = snap.State.Clone()
		bad.State.Accounts[bob.Address].Balance += 999
		if err := VerifySnapshot(bad, chainID, node1.genesisHash); err == nil {
			t.Fatalf("expected modified state balance to fail VerifySnapshot")
		}
	})

	t.Run("forged_state_root", func(t *testing.T) {
		bad := snap
		bad.StateRoot = ZeroHash
		if err := VerifySnapshot(bad, chainID, node1.genesisHash); err == nil {
			t.Fatalf("expected forged state_root to fail VerifySnapshot")
		}
	})

	t.Run("forged_signature", func(t *testing.T) {
		bad := snap
		bad.Signature = strings.Repeat("bb", 64)
		if err := VerifySnapshot(bad, chainID, node1.genesisHash); err == nil {
			t.Fatalf("expected forged signature to fail VerifySnapshot")
		}
	})

	t.Run("wrong_genesis_hash", func(t *testing.T) {
		if err := VerifySnapshot(snap, chainID, ZeroHash); err == nil {
			t.Fatalf("expected wrong genesis_hash to fail VerifySnapshot")
		}
	})

	t.Run("non_validator_signer", func(t *testing.T) {
		badSnap, err := CreateSnapshot(node1.StateSnapshot(), snap.LatestBlock, node1.genesisHash, outsider)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifySnapshot(badSnap, chainID, node1.genesisHash); err == nil {
			t.Fatalf("expected non-validator snapshot signer to fail VerifySnapshot")
		}
	})

	// Fast state-sync restore onto a brand-new node2 at height 3!
	home2 := filepath.Join(t.TempDir(), "node2")
	node2Key, _ := GenerateKeyPair("node2")
	if _, err := RestoreSnapshot(home2, gen, snap, node2Key); err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	node2, err := OpenNode(home2)
	if err != nil {
		t.Fatalf("OpenNode on state-synced dir: %v", err)
	}
	st2, _ := node2.Status()
	if st2.Height != 3 || st2.StateRoot != snap.StateRoot || st2.GenesisHash != node1.genesisHash {
		t.Fatalf("unexpected state-synced node2 status: %+v", st2)
	}

	// Start node1 HTTP server, commit blocks 4 & 5 on node1, and sync node2 from height 3 -> 5!
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- node1.ServeWithOptions(ctx, ServeOptions{
			RPCAddr: "127.0.0.1:0",
			OnListen: func(rpcAddr net.Addr, _ net.Addr) {
				ready <- "http://" + rpcAddr.String()
			},
		})
	}()
	node1URL := <-ready
	defer func() {
		cancel()
		<-done
	}()

	tx4, _ := NewSignedTx(chainID, TxTypeTransfer, 2, 0, TransferPayload{To: bob.Address, Amount: 1_000_000}, val)
	submitAndCommit(t, node1, tx4)
	tx5, _ := NewSignedTx(chainID, TxTypeTransfer, 3, 0, TransferPayload{To: bob.Address, Amount: 2_000_000}, val)
	submitAndCommit(t, node1, tx5)

	if err := node2.ConnectPeer(node1URL); err != nil {
		t.Fatalf("node2 ConnectPeer: %v", err)
	}
	synced, err := node2.SyncFromPeers()
	if err != nil || synced != 2 {
		t.Fatalf("node2 SyncFromPeers failed: synced=%d err=%v", synced, err)
	}
	st1, _ := node1.Status()
	st2, _ = node2.Status()
	if st2.Height != 5 || st2.LastBlockHash != st1.LastBlockHash || st2.StateRoot != st1.StateRoot {
		t.Fatalf("node2 did not converge after state-sync catch-up: node1=%+v node2=%+v", st1, st2)
	}

	// VerifyChain must pass on the state-synced directory!
	rep, err := VerifyChain(home2)
	if err != nil || !rep.Valid || rep.TipHeight != 5 {
		t.Fatalf("VerifyChain on state-synced node2 failed: %v %+v", err, rep)
	}
}

func TestIndexerQueryEndpoints(t *testing.T) {
	home := t.TempDir()
	val, _ := GenerateKeyPair("val-1")
	bob, _ := GenerateKeyPair("bob")
	chainID := "0ai-idx-1"

	gen, _ := BuildGenesisFromProject("", val, "validator-1", chainID, 20_000_000_000)
	if _, _, _, err := InitStore(home, gen, val); err != nil {
		t.Fatal(err)
	}
	node, _ := OpenNode(home)

	tx1, _ := NewSignedTx(chainID, TxTypeTransfer, 0, 10, TransferPayload{To: bob.Address, Amount: 500_000_000}, val)
	submitAndCommit(t, node, tx1)
	tx2, _ := NewSignedTx(chainID, TxTypeAttestationSubmit, 0, 0, AttestationSubmitPayload{
		AttestationID:  "att-idx-1",
		ServiceID:      "svc-alpha",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:alpha1",
		Verdict:        VerdictPass,
		Bond:           25_000_000,
	}, bob)
	submitAndCommit(t, node, tx2)
	tx3, _ := NewSignedTx(chainID, TxTypeGovPropose, 1, 0, GovProposePayload{
		Title:       "Pause Test",
		Description: "Indexer test",
		Deposit:     10_000_000,
		Action:      &GovernanceAction{Type: GovActionEmergencyPause},
	}, val)
	submitAndCommit(t, node, tx3)

	ts := httptest.NewServer(node.HTTPHandler())
	defer ts.Close()

	// 1. /indexer/txs?address=<bob>&type=transfer (matches bob as recipient!)
	var txResp struct {
		Total int         `json:"total"`
		Txs   []IndexedTx `json:"txs"`
	}
	getJSON(t, ts.URL+"/indexer/txs?address="+bob.Address+"&type=transfer", &txResp)
	if txResp.Total != 1 || txResp.Txs[0].TxHash != tx1.Hash {
		t.Fatalf("unexpected /indexer/txs response: %+v", txResp)
	}

	// 2. /indexer/attestations?service_id=svc-alpha&artifact_digest=sha256:alpha1&status=pending
	var attResp struct {
		Total        int           `json:"total"`
		Attestations []Attestation `json:"attestations"`
	}
	getJSON(t, ts.URL+"/indexer/attestations?service_id=svc-alpha&artifact_digest=sha256:alpha1&auditor="+bob.Address+"&status=pending", &attResp)
	if attResp.Total != 1 || attResp.Attestations[0].ID != "att-idx-1" {
		t.Fatalf("unexpected /indexer/attestations response: %+v", attResp)
	}

	// 3. /indexer/proposals?status=voting&action=emergency_pause&proposer=<val>
	var propResp struct {
		Total     int        `json:"total"`
		Proposals []Proposal `json:"proposals"`
	}
	getJSON(t, ts.URL+"/indexer/proposals?status=voting&action=emergency_pause&proposer="+val.Address, &propResp)
	if propResp.Total != 1 || propResp.Proposals[0].ID != 1 {
		t.Fatalf("unexpected /indexer/proposals response: %+v", propResp)
	}
}

func getJSON(t *testing.T, url string, dest any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s failed: %v %v", url, err, resp)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
}
