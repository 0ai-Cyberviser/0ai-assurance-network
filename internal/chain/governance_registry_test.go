package chain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func submitAndCommit(t *testing.T, node *Node, tx Transaction) *Block {
	t.Helper()
	if _, err := node.SubmitTx(tx); err != nil {
		t.Fatalf("SubmitTx (%s): %v", tx.Type, err)
	}
	b, err := node.ProduceBlock(false)
	if err != nil || b == nil {
		t.Fatalf("ProduceBlock (%s): %v %+v", tx.Type, err, b)
	}
	return b
}

func proposeVoteTallyExecute(t *testing.T, node *Node, kp KeyPair, chainID string, nonce *uint64, title string, action *GovernanceAction) uint64 {
	t.Helper()
	snap := node.StateSnapshot()
	propID := snap.NextProposalID
	deposit := snap.ProposalBond

	txP, err := NewSignedTx(chainID, TxTypeGovPropose, *nonce, 0, GovProposePayload{
		Title:       title,
		Description: "automated governance test",
		House:       HouseSafetyCouncil,
		Deposit:     deposit,
		Action:      action,
	}, kp)
	if err != nil {
		t.Fatal(err)
	}
	*nonce++
	submitAndCommit(t, node, txP)

	txV, _ := NewSignedTx(chainID, TxTypeGovVote, *nonce, 0, GovVotePayload{ProposalID: propID, Option: VoteOptionYes}, kp)
	*nonce++
	submitAndCommit(t, node, txV)

	txT, _ := NewSignedTx(chainID, TxTypeGovTally, *nonce, 0, GovTallyPayload{ProposalID: propID}, kp)
	*nonce++
	submitAndCommit(t, node, txT)

	txE, _ := NewSignedTx(chainID, TxTypeGovExecute, *nonce, 0, GovExecutePayload{ProposalID: propID}, kp)
	*nonce++
	submitAndCommit(t, node, txE)
	return propID
}

func TestOnChainGovernanceExecutionAllActionsAndPauseEnforcement(t *testing.T) {
	home := t.TempDir()
	val, _ := GenerateKeyPair("val-1")
	grantee, _ := GenerateKeyPair("grantee")
	chainID := "0ai-m3-gov-1"

	gen, err := BuildGenesisFromProject("", val, "validator-1", chainID, 20_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := InitStore(home, gen, val); err != nil {
		t.Fatal(err)
	}
	node, err := OpenNode(home)
	if err != nil {
		t.Fatal(err)
	}
	var nonce uint64

	// 1. param_update: change proposal_bond, appeal_window_blocks, and fee_split_bps.
	newBond := uint64(15_000_000)
	newAppealWin := uint64(3)
	proposeVoteTallyExecute(t, node, val, chainID, &nonce, "Update Params", &GovernanceAction{
		Type:               GovActionParamUpdate,
		ProposalBond:       &newBond,
		AppealWindowBlocks: &newAppealWin,
		FeeSplitBps: map[string]uint64{
			"treasury":         5000,
			"validators":       2500,
			"safety_grants":    1500,
			"incident_reserve": 1000,
		},
	})
	st := node.StateSnapshot()
	if st.ProposalBond != newBond || st.AppealWindowBlocks != newAppealWin || st.FeeSplitBps["treasury"] != 5000 {
		t.Fatalf("param_update did not take effect: %+v", st)
	}

	// 2. treasury_spend: disburse 500_000_000 u0aig to grantee.
	proposeVoteTallyExecute(t, node, val, chainID, &nonce, "Safety Grant", &GovernanceAction{
		Type:      GovActionTreasurySpend,
		Recipient: grantee.Address,
		Amount:    500_000_000,
		Reason:    "Q1 bug bounty grant",
	})
	st = node.StateSnapshot()
	if st.Accounts[grantee.Address].Balance != 500_000_000 || len(st.TreasurySpends) != 1 {
		t.Fatalf("treasury_spend did not credit grantee or record audit")
	}

	// 3. signer_rotation: activate epoch 1 signer set.
	proposeVoteTallyExecute(t, node, val, chainID, &nonce, "Rotate Checkpoint Signers", &GovernanceAction{
		Type:         GovActionSignerRotation,
		Signers:      []string{"signer-chair-v2", "signer-safety-v2"},
		PolicyDigest: "sha256:policy-v2-digest",
		ReceiptID:    "rot-receipt-001",
	})
	st = node.StateSnapshot()
	if st.SignerEpoch != 1 || len(st.ActiveSigners) != 2 || st.SignerPolicyDigest != "sha256:policy-v2-digest" {
		t.Fatalf("signer_rotation did not take effect: epoch=%d signers=%v", st.SignerEpoch, st.ActiveSigners)
	}

	// 4. emergency_pause: activate pause and prove non-governance transfer is rejected!
	proposeVoteTallyExecute(t, node, val, chainID, &nonce, "Emergency Pause", &GovernanceAction{
		Type: GovActionEmergencyPause,
	})
	if !node.StateSnapshot().Paused {
		t.Fatalf("expected chain to be paused")
	}
	txBlocked, _ := NewSignedTx(chainID, TxTypeTransfer, nonce, 0, TransferPayload{
		To:     grantee.Address,
		Amount: 1000,
	}, val)
	if _, err := node.SubmitTx(txBlocked); err == nil {
		t.Fatalf("expected transfer to be rejected while chain is in emergency pause")
	}

	// 5. emergency_unpause: governance remains enabled during pause and lifts pause.
	proposeVoteTallyExecute(t, node, val, chainID, &nonce, "Emergency Unpause", &GovernanceAction{
		Type: GovActionEmergencyUnpause,
	})
	if node.StateSnapshot().Paused {
		t.Fatalf("expected chain to be unpaused")
	}
	txAllowed, _ := NewSignedTx(chainID, TxTypeTransfer, nonce, 0, TransferPayload{
		To:     grantee.Address,
		Amount: 1000,
	}, val)
	nonce++
	submitAndCommit(t, node, txAllowed)

	// Full cryptographic replay verification from genesis must pass!
	rep, err := VerifyChain(home)
	if err != nil || !rep.Valid {
		t.Fatalf("VerifyChain failed after governance executions: %v %+v", err, rep)
	}
}

func TestRegistryReleaseGatingAndAttestationAppealLifecycle(t *testing.T) {
	home := t.TempDir()
	val, _ := GenerateKeyPair("val-1")
	auditor, _ := GenerateKeyPair("auditor")
	appellant, _ := GenerateKeyPair("appellant")
	chainID := "0ai-m3-reg-1"

	gen, _ := BuildGenesisFromProject("", val, "validator-1", chainID, 20_000_000_000)
	if _, _, _, err := InitStore(home, gen, val); err != nil {
		t.Fatal(err)
	}
	node, err := OpenNode(home)
	if err != nil {
		t.Fatal(err)
	}

	// Fund auditor & appellant
	var valNonce, audNonce, appNonce uint64
	for _, target := range []string{auditor.Address, appellant.Address} {
		txF, _ := NewSignedTx(chainID, TxTypeTransfer, valNonce, 0, TransferPayload{To: target, Amount: 1_000_000_000}, val)
		valNonce++
		submitAndCommit(t, node, txF)
	}

	// 1. Register service & propose release.
	txReg, _ := NewSignedTx(chainID, TxTypeRegisterService, valNonce, 0, RegisterServicePayload{
		ServiceID:      "svc-router",
		Name:           "0AI Safety Model Router",
		RepoURL:        "https://github.com/0ai-Cyberviser/0ai-assurance-network",
		MetadataDigest: "sha256:meta-1",
	}, val)
	valNonce++
	submitAndCommit(t, node, txReg)

	txRel, _ := NewSignedTx(chainID, TxTypeProposeRelease, valNonce, 0, ProposeReleasePayload{
		ServiceID:      "svc-router",
		Version:        "v1.0.0",
		ArtifactDigest: "sha256:artifact-v1",
	}, val)
	valNonce++
	submitAndCommit(t, node, txRel)

	// 2. Attempting to activate release BEFORE finalized passing attestation must fail!
	txActEarly, _ := NewSignedTx(chainID, TxTypeActivateRelease, valNonce, 0, ActivateReleasePayload{
		ServiceID: "svc-router",
		Version:   "v1.0.0",
	}, val)
	if _, err := node.SubmitTx(txActEarly); err == nil {
		t.Fatalf("expected activate_release without finalized attestation to fail")
	}

	// 3. Submit attestation #1 -> appeal inside appeal window -> uphold appeal (revokes attestation #1).
	txAtt1, _ := NewSignedTx(chainID, TxTypeAttestationSubmit, audNonce, 0, AttestationSubmitPayload{
		AttestationID:  "att-bad-1",
		ServiceID:      "svc-router",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:artifact-v1",
		Verdict:        VerdictPass,
		Bond:           25_000_000,
	}, auditor)
	audNonce++
	submitAndCommit(t, node, txAtt1)

	txAppeal, _ := NewSignedTx(chainID, TxTypeAppealAttestation, appNonce, 0, AppealAttestationPayload{
		AttestationID: "att-bad-1",
		Reason:        "missing red-team benchmark",
		Bond:          25_000_000,
	}, appellant)
	appNonce++
	submitAndCommit(t, node, txAppeal)

	txResolveUphold, _ := NewSignedTx(chainID, TxTypeResolveAppeal, valNonce, 0, ResolveAppealPayload{
		AttestationID:   "att-bad-1",
		Uphold:          true,
		ResolutionNotes: "confirmed missing benchmark",
	}, val)
	valNonce++
	submitAndCommit(t, node, txResolveUphold)
	if node.StateSnapshot().Attestations["att-bad-1"].Status != AttestationStatusRevoked {
		t.Fatalf("expected att-bad-1 to be revoked after upheld appeal")
	}

	// 4. Submit attestation #2 -> wait past appeal window (2 blocks) -> finalize -> activate release!
	txAtt2, _ := NewSignedTx(chainID, TxTypeAttestationSubmit, audNonce, 0, AttestationSubmitPayload{
		AttestationID:  "att-good-2",
		ServiceID:      "svc-router",
		ReleaseVersion: "v1.0.0",
		ArtifactDigest: "sha256:artifact-v1",
		Verdict:        VerdictPass,
		Notes:          "full red-team suite passed",
		Bond:           25_000_000,
	}, auditor)
	audNonce++
	submitAndCommit(t, node, txAtt2)

	// Finalizing immediately before deadline must fail.
	txFinEarly, _ := NewSignedTx(chainID, TxTypeFinalizeAttestation, audNonce, 0, FinalizeAttestationPayload{
		AttestationID: "att-good-2",
	}, auditor)
	if _, err := node.SubmitTx(txFinEarly); err == nil {
		t.Fatalf("expected finalize_attestation before appeal deadline to fail")
	}

	// Advance 1 block so next block height >= AppealDeadlineHeight.
	if _, err := node.ProduceBlock(true); err != nil {
		t.Fatal(err)
	}
	txFin, _ := NewSignedTx(chainID, TxTypeFinalizeAttestation, audNonce, 0, FinalizeAttestationPayload{
		AttestationID: "att-good-2",
	}, auditor)
	audNonce++
	submitAndCommit(t, node, txFin)

	// Now activate_release must succeed!
	txAct, _ := NewSignedTx(chainID, TxTypeActivateRelease, valNonce, 0, ActivateReleasePayload{
		ServiceID: "svc-router",
		Version:   "v1.0.0",
	}, val)
	valNonce++
	submitAndCommit(t, node, txAct)

	rel := node.StateSnapshot().Releases[ReleaseKey("svc-router", "v1.0.0")]
	if rel == nil || rel.Status != ReleaseStatusActive || rel.AttestationID != "att-good-2" {
		t.Fatalf("expected release to be active with att-good-2, got %+v", rel)
	}

	// 5. Retire service and confirm new release proposals are rejected.
	txRetire, _ := NewSignedTx(chainID, TxTypeRetireService, valNonce, 0, RetireServicePayload{
		ServiceID: "svc-router",
		Reason:    "superseded by v2 architecture",
	}, val)
	valNonce++
	submitAndCommit(t, node, txRetire)

	txRelAfterRetire, _ := NewSignedTx(chainID, TxTypeProposeRelease, valNonce, 0, ProposeReleasePayload{
		ServiceID:      "svc-router",
		Version:        "v2.0.0",
		ArtifactDigest: "sha256:artifact-v2",
	}, val)
	if _, err := node.SubmitTx(txRelAfterRetire); err == nil {
		t.Fatalf("expected propose_release on retired service to fail")
	}

	// 6. Verify new HTTP RPC endpoints (/params, /gov/signers, /registry/services, /registry/releases).
	ts := httptest.NewServer(node.HTTPHandler())
	defer ts.Close()
	for _, ep := range []string{"/params", "/gov/signers", "/registry/services", "/registry/services?id=svc-router", "/registry/releases?service_id=svc-router"} {
		resp, err := http.Get(ts.URL + ep)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: %v %v", ep, err, resp)
		}
		var decoded map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			t.Fatalf("decode %s: %v", ep, err)
		}
		resp.Body.Close()
	}

	// 7. Full cryptographic VerifyChain replay from genesis.
	rep, err := VerifyChain(home)
	if err != nil || !rep.Valid {
		t.Fatalf("VerifyChain failed: %v %+v", err, rep)
	}
}
