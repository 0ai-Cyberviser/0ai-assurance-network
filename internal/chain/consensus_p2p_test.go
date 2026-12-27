package chain

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWeightedRoundRobinProposerSelection(t *testing.T) {
	powers := []uint64{20, 15, 15, 15, 12, 12, 11}
	vals := make(map[string]*Validator, len(powers))
	for i, p := range powers {
		kp, err := GenerateKeyPair("")
		if err != nil {
			t.Fatal(err)
		}
		id := "val-" + string(rune('1'+i))
		vals[id] = &Validator{
			ID:          id,
			Moniker:     id,
			Address:     kp.Address,
			PubKey:      kp.PubKeyHex(),
			VotingPower: p,
			SelfBond:    DefaultMinSelfBond,
			Active:      true,
		}
	}

	if got := TotalVotingPower(vals); got != 100 {
		t.Fatalf("expected total power 100, got %d", got)
	}
	if got := QuorumVotingPower(100); got != 67 {
		t.Fatalf("expected quorum 67, got %d", got)
	}

	// Over one full period of 100 heights, each validator must be selected exact VotingPower times.
	counts := make(map[string]uint64)
	for h := uint64(0); h < 100; h++ {
		p1, err := SelectProposer(vals, h, 0)
		if err != nil {
			t.Fatalf("SelectProposer(%d): %v", h, err)
		}
		p2, err := SelectProposer(vals, h, 0)
		if err != nil || p1.Address != p2.Address {
			t.Fatalf("SelectProposer not deterministic at height %d", h)
		}
		counts[p1.ID]++
	}
	for id, v := range vals {
		if counts[id] != v.VotingPower {
			t.Fatalf("validator %s selected %d times, expected %d", id, counts[id], v.VotingPower)
		}
	}

	// Round rotation must change proposer between rounds.
	pR0, _ := SelectProposer(vals, 1, 0)
	pR1, _ := SelectProposer(vals, 1, 1)
	if pR0.ID == pR1.ID {
		t.Fatalf("expected round 1 proposer to differ from round 0 proposer (%s)", pR0.ID)
	}
}

func TestBFTCommitCertificateAndTamperDetection(t *testing.T) {
	keys := make([]KeyPair, 4)
	vals := make(map[string]*Validator, 4)
	for i := 0; i < 4; i++ {
		kp, err := GenerateKeyPair("")
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = kp
		id := "val-" + string(rune('1'+i))
		vals[id] = &Validator{
			ID:          id,
			Moniker:     id,
			Address:     kp.Address,
			PubKey:      kp.PubKeyHex(),
			VotingPower: 25,
			SelfBond:    DefaultMinSelfBond,
			Active:      true,
		}
	}
	outsider, _ := GenerateKeyPair("outsider")

	blk := Block{
		Header: BlockHeader{
			Height:    1,
			ChainID:   "0ai-bft-test",
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			PrevHash:  ZeroHash,
			StateRoot: SHA256Hex([]byte("state")),
		},
		Transactions: []Transaction{},
	}
	if err := blk.Sign(keys[0]); err != nil {
		t.Fatal(err)
	}

	v0, _ := SignPrecommit(blk.Header.ChainID, 1, 0, blk.Hash, keys[0])
	v1, _ := SignPrecommit(blk.Header.ChainID, 1, 0, blk.Hash, keys[1])
	v2, _ := SignPrecommit(blk.Header.ChainID, 1, 0, blk.Hash, keys[2])
	vOut, _ := SignPrecommit(blk.Header.ChainID, 1, 0, blk.Hash, outsider)

	validCert := &CommitCertificate{
		Height:    1,
		Round:     0,
		BlockHash: blk.Hash,
		Votes:     []PrecommitVote{v0, v1, v2}, // 75 >= 67
	}
	if err := VerifyCommitCertificate(validCert, blk, vals); err != nil {
		t.Fatalf("expected valid 3/4 commit cert to pass: %v", err)
	}

	t.Run("forged_precommit_signature", func(t *testing.T) {
		bad := v2
		bad.Signature = strings.Repeat("aa", 64)
		cert := &CommitCertificate{Height: 1, Round: 0, BlockHash: blk.Hash, Votes: []PrecommitVote{v0, v1, bad}}
		if err := VerifyCommitCertificate(cert, blk, vals); err == nil {
			t.Fatalf("expected forged precommit signature to fail")
		}
	})

	t.Run("insufficient_quorum", func(t *testing.T) {
		cert := &CommitCertificate{Height: 1, Round: 0, BlockHash: blk.Hash, Votes: []PrecommitVote{v0, v1}} // 50 < 67
		if err := VerifyCommitCertificate(cert, blk, vals); err == nil {
			t.Fatalf("expected 50/100 voting power (< 67 quorum) to fail")
		}
	})

	t.Run("duplicate_validator_vote", func(t *testing.T) {
		cert := &CommitCertificate{Height: 1, Round: 0, BlockHash: blk.Hash, Votes: []PrecommitVote{v0, v0, v1}}
		if err := VerifyCommitCertificate(cert, blk, vals); err == nil {
			t.Fatalf("expected duplicate validator vote to fail")
		}
	})

	t.Run("wrong_block_hash_in_commit_cert", func(t *testing.T) {
		wrongHash := SHA256Hex([]byte("other-block"))
		w0, _ := SignPrecommit(blk.Header.ChainID, 1, 0, wrongHash, keys[0])
		w1, _ := SignPrecommit(blk.Header.ChainID, 1, 0, wrongHash, keys[1])
		w2, _ := SignPrecommit(blk.Header.ChainID, 1, 0, wrongHash, keys[2])
		cert := &CommitCertificate{Height: 1, Round: 0, BlockHash: wrongHash, Votes: []PrecommitVote{w0, w1, w2}}
		if err := VerifyCommitCertificate(cert, blk, vals); err == nil {
			t.Fatalf("expected mismatched block hash in commit cert to fail")
		}
	})

	t.Run("non_validator_signer", func(t *testing.T) {
		cert := &CommitCertificate{Height: 1, Round: 0, BlockHash: blk.Hash, Votes: []PrecommitVote{v0, v1, vOut}}
		if err := VerifyCommitCertificate(cert, blk, vals); err == nil {
			t.Fatalf("expected non-validator precommit signer to fail")
		}
	})
}

type testClusterNode struct {
	id     string
	home   string
	key    KeyPair
	node   *Node
	url    string
	cancel context.CancelFunc
	done   chan error
}

func startTestCluster(t *testing.T, count int, chainID string) ([]*testClusterNode, GenesisConfig, Block) {
	t.Helper()
	keys := make([]KeyPair, count)
	vals := make([]Validator, count)
	accs := []GenesisAccount{{Address: TreasuryAddress, Balance: 100_000_000_000}}
	for i := 0; i < count; i++ {
		kp, err := GenerateKeyPair("")
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = kp
		id := "val-" + string(rune('1'+i))
		vals[i] = Validator{
			ID:          id,
			Moniker:     id,
			Address:     kp.Address,
			PubKey:      kp.PubKeyHex(),
			VotingPower: 25,
			SelfBond:    DefaultMinSelfBond,
			Active:      true,
		}
		accs = append(accs, GenesisAccount{Address: kp.Address, Balance: 10_000_000_000, Reputation: 10})
	}
	genesis := GenesisConfig{
		ChainID:        chainID,
		GenesisTime:    time.Now().UTC().Format(time.RFC3339Nano),
		BaseDenom:      DefaultBaseDenom,
		DisplayDenom:   DefaultDisplayDenom,
		ProposalBond:   DefaultProposalBond,
		MinSelfBond:    DefaultMinSelfBond,
		MinAuditorBond: DefaultMinAuditorBond,
		Accounts:       accs,
		Validators:     vals,
	}
	st, err := NewStateFromGenesis(genesis)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := st.StateRoot()
	genBlock := Block{
		Header: BlockHeader{
			Height:    0,
			ChainID:   genesis.ChainID,
			Timestamp: genesis.GenesisTime,
			PrevHash:  ZeroHash,
			StateRoot: root,
		},
		Transactions: []Transaction{},
	}
	if err := genBlock.Sign(keys[0]); err != nil {
		t.Fatal(err)
	}

	cluster := make([]*testClusterNode, count)
	baseDir := t.TempDir()
	for i := 0; i < count; i++ {
		id := vals[i].ID
		home := filepath.Join(baseDir, id)
		if _, _, err := InitStoreWithGenesisBlock(home, genesis, genBlock, keys[i]); err != nil {
			t.Fatalf("init %s: %v", id, err)
		}
		n, err := OpenNode(home)
		if err != nil {
			t.Fatalf("open %s: %v", id, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan string, 1)
		done := make(chan error, 1)
		go func(nd *Node) {
			done <- nd.ServeWithOptions(ctx, ServeOptions{
				RPCAddr:   "127.0.0.1:0",
				BlockTime: 0,
				OnListen: func(rpcAddr net.Addr, _ net.Addr) {
					ready <- "http://" + rpcAddr.String()
				},
			})
		}(n)
		url := <-ready
		cluster[i] = &testClusterNode{
			id:     id,
			home:   home,
			key:    keys[i],
			node:   n,
			url:    url,
			cancel: cancel,
			done:   done,
		}
	}

	t.Cleanup(func() {
		for _, cn := range cluster {
			if cn.cancel != nil {
				cn.cancel()
				<-cn.done
				cn.cancel = nil
			}
		}
	})

	// Full mesh handshake
	for i, a := range cluster {
		for j, b := range cluster {
			if i == j {
				continue
			}
			if err := a.node.ConnectPeer(b.url); err != nil {
				t.Fatalf("connect %s -> %s: %v", a.id, b.id, err)
			}
		}
	}
	return cluster, genesis, genBlock
}

func TestMultiNodeP2PHandshakeGenesisMismatchBFTAndCatchUpSync(t *testing.T) {
	cluster, _, _ := startTestCluster(t, 4, "0ai-p2p-bft-1")

	// 1. Verify a foreign node with a different genesis is rejected during handshake.
	foreignHome := filepath.Join(t.TempDir(), "foreign")
	foreignKey, _ := GenerateKeyPair("foreign")
	foreignGen, _ := BuildGenesisFromProject("", foreignKey, "foreign-1", "0ai-other-99", 10_000_000_000)
	if _, _, _, err := InitStore(foreignHome, foreignGen, foreignKey); err != nil {
		t.Fatal(err)
	}
	foreignNode, _ := OpenNode(foreignHome)
	if err := foreignNode.ConnectPeer(cluster[0].url); err == nil {
		t.Fatalf("expected handshake with mismatched chain_id/genesis_hash to be rejected")
	}

	// 2. Submit transfer + gov proposal + attestation through val-1 and commit via BFT consensus.
	tx1, _ := NewSignedTx("0ai-p2p-bft-1", TxTypeTransfer, 0, 100, TransferPayload{
		To:     cluster[1].key.Address,
		Amount: 500_000_000,
		Memo:   "bft-transfer",
	}, cluster[0].key)
	if _, err := cluster[0].node.SubmitTx(tx1); err != nil {
		t.Fatalf("SubmitTx tx1: %v", err)
	}
	cluster[0].node.GossipTx(tx1, true)
	b1, err := cluster[0].node.TriggerBlockCommit(false)
	if err != nil || b1 == nil {
		t.Fatalf("commit block 1 failed: %v %+v", err, b1)
	}
	if b1.Commit == nil || len(b1.Commit.Votes) < 3 {
		t.Fatalf("expected >= 3 BFT precommit votes on block 1, got %+v", b1.Commit)
	}

	// All 4 validators should converge on height 1 with identical block hash & state root.
	for _, cn := range cluster {
		st, err := cn.node.Status()
		if err != nil {
			t.Fatal(err)
		}
		if st.Height != 1 || st.LastBlockHash != b1.Hash || st.StateRoot != b1.Header.StateRoot {
			t.Fatalf("node %s did not converge on block 1: %+v", cn.id, st)
		}
	}

	// 3. Stop val-4 (leaving 3/4 = 75% voting power >= 67% quorum) and commit blocks 2 & 3.
	cluster[3].cancel()
	<-cluster[3].done
	cluster[3].cancel = nil

	tx2, _ := NewSignedTx("0ai-p2p-bft-1", TxTypeGovPropose, 1, 0, GovProposePayload{
		Title:       "BFT Governance Proposal",
		Description: "Committed while val-4 is offline",
		Deposit:     10_000_000,
	}, cluster[0].key)
	if _, err := cluster[0].node.SubmitTx(tx2); err != nil {
		t.Fatal(err)
	}
	cluster[0].node.GossipTx(tx2, true)
	b2, err := cluster[0].node.TriggerBlockCommit(false)
	if err != nil || b2 == nil || b2.Header.Height != 2 {
		t.Fatalf("commit block 2 with 3/4 online failed: %v %+v", err, b2)
	}

	tx3, _ := NewSignedTx("0ai-p2p-bft-1", TxTypeAttestationSubmit, 0, 0, AttestationSubmitPayload{
		AttestationID:  "att-bft-001",
		ServiceID:      "svc-bft",
		ReleaseVersion: "v2.0.0",
		ArtifactDigest: "sha256:beefcafe",
		Verdict:        VerdictPass,
		Bond:           25_000_000,
	}, cluster[1].key)
	if _, err := cluster[1].node.SubmitTx(tx3); err != nil {
		t.Fatal(err)
	}
	cluster[1].node.GossipTx(tx3, true)
	b3, err := cluster[1].node.TriggerBlockCommit(false)
	if err != nil || b3 == nil || b3.Header.Height != 3 {
		t.Fatalf("commit block 3 with 3/4 online failed: %v %+v", err, b3)
	}

	// 4. Restart val-4 from disk, reconnect to val-1, and catch up from height 1 -> 3!
	restartedVal4, err := OpenNode(cluster[3].home)
	if err != nil {
		t.Fatalf("reopen val-4: %v", err)
	}
	if err := restartedVal4.ConnectPeer(cluster[0].url); err != nil {
		t.Fatalf("val-4 reconnect: %v", err)
	}
	synced, err := restartedVal4.SyncFromPeers()
	if err != nil {
		t.Fatalf("val-4 SyncFromPeers: %v", err)
	}
	if synced != 2 {
		t.Fatalf("expected val-4 to sync 2 blocks (2 and 3), synced %d", synced)
	}
	st4, _ := restartedVal4.Status()
	if st4.Height != 3 || st4.LastBlockHash != b3.Hash || st4.StateRoot != b3.Header.StateRoot {
		t.Fatalf("val-4 did not catch up cleanly: %+v", st4)
	}

	// 5. Offline cryptographic VerifyChain must pass on all 4 validator directories.
	for _, cn := range cluster {
		rep, err := VerifyChain(cn.home)
		if err != nil || !rep.Valid || rep.BlocksVerified != 4 || rep.TransactionsTotal != 3 {
			t.Fatalf("VerifyChain failed on %s: %v %+v", cn.id, err, rep)
		}
	}
}
