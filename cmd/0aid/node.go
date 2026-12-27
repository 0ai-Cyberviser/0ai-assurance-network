package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/0ai-Cyberviser/0ai-assurance-network/internal/chain"
)

func runKeys(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: 0aid keys <new|show> [flags]")
	}
	switch args[0] {
	case "new":
		fs := flag.NewFlagSet("keys new", flag.ContinueOnError)
		name := fs.String("name", "operator", "key label")
		out := fs.String("out", "", "path to save key json (0600)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		kp, err := chain.GenerateKeyPair(*name)
		if err != nil {
			return err
		}
		if strings.TrimSpace(*out) != "" {
			clean := filepath.Clean(*out)
			if err := chain.SaveKeyFile(clean, kp); err != nil {
				return err
			}
			return printJSON(map[string]any{
				"name":       kp.Name,
				"address":    kp.Address,
				"public_key": kp.PubKeyHex(),
				"key_file":   clean,
			})
		}
		return printJSON(kp.ToKeyFile())

	case "show":
		fs := flag.NewFlagSet("keys show", flag.ContinueOnError)
		keyPath := fs.String("key", "", "path to key json file")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*keyPath) == "" {
			return errors.New("keys show requires --key")
		}
		kp, err := chain.LoadKeyFile(*keyPath)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"name":       kp.Name,
			"address":    kp.Address,
			"public_key": kp.PubKeyHex(),
		})

	default:
		return errors.New("usage: 0aid keys <new|show> [flags]")
	}
}

func runNode(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: 0aid node <init|start|status|verify|snapshot|sync-snapshot> [flags]")
	}
	switch args[0] {
	case "init":
		fs := flag.NewFlagSet("node init", flag.ContinueOnError)
		home := fs.String("home", "", "chain data directory")
		root := fs.String("root", "", "optional repository root containing config/genesis and config/network-topology.json")
		chainID := fs.String("chain-id", "", "override chain ID")
		moniker := fs.String("moniker", "validator-1", "validator moniker")
		initialBalance := fs.Uint64("initial-balance", chain.DefaultInitialBalance, "initial proposer balance in base denom")
		keyPath := fs.String("key", "", "optional existing Ed25519 key file for proposer")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("node init requires --home")
		}
		var kp chain.KeyPair
		var err error
		if strings.TrimSpace(*keyPath) != "" {
			kp, err = chain.LoadKeyFile(*keyPath)
		} else {
			kp, err = chain.GenerateKeyPair(*moniker)
		}
		if err != nil {
			return err
		}
		genesis, err := chain.BuildGenesisFromProject(*root, kp, *moniker, *chainID, *initialBalance)
		if err != nil {
			return err
		}
		st, _, genBlock, err := chain.InitStore(*home, genesis, kp)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"initialized":     true,
			"home":            st.Home,
			"chain_id":        genesis.ChainID,
			"base_denom":      genesis.BaseDenom,
			"proposer":        kp.Address,
			"node_key_path":   st.NodeKeyPath(),
			"genesis_path":    st.GenesisPath(),
			"genesis_hash":    genBlock.Hash,
			"state_root":      genBlock.Header.StateRoot,
			"initial_balance": *initialBalance,
		})

	case "start":
		fs := flag.NewFlagSet("node start", flag.ContinueOnError)
		home := fs.String("home", "", "chain data directory")
		rpcAddr := fs.String("rpc-addr", "127.0.0.1:26657", "HTTP JSON-RPC listen address")
		p2pListen := fs.String("p2p-listen", "", "optional dedicated HTTP P2P listen address (defaults to sharing --rpc-addr)")
		metricsListen := fs.String("metrics-listen", "", "optional dedicated Prometheus /metrics listen address (e.g. 127.0.0.1:26660)")
		p2pURL := fs.String("p2p-url", "", "advertised P2P URL (defaults to http://<p2p-listen> or http://<rpc-addr>)")
		peersCSV := fs.String("peers", "", "comma-separated persistent peer P2P URLs")
		seedsCSV := fs.String("seeds", "", "comma-separated seed node P2P URLs")
		blockTime := fs.Duration("block-time", 2*time.Second, "block production interval (0 for on-demand only)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("node start requires --home")
		}
		node, err := chain.OpenNode(*home)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		return node.ServeWithOptions(ctx, chain.ServeOptions{
			RPCAddr:     *rpcAddr,
			P2PAddr:     *p2pListen,
			MetricsAddr: *metricsListen,
			P2PURL:      *p2pURL,
			Peers:       splitCSV(*peersCSV),
			Seeds:       splitCSV(*seedsCSV),
			BlockTime:   *blockTime,
			OnListen: func(rAddr net.Addr, pAddr net.Addr) {
				st, _ := node.Status()
				p2pInfo := "shared"
				if pAddr != nil {
					p2pInfo = "http://" + pAddr.String()
				}
				fmt.Fprintf(os.Stderr, "0aid node started: chain_id=%s height=%d rpc=http://%s p2p=%s proposer=%s quorum=%d/%d\n",
					st.ChainID, st.Height, rAddr.String(), p2pInfo, st.Proposer, st.QuorumVotingPower, st.TotalVotingPower)
			},
		})

	case "status":
		fs := flag.NewFlagSet("node status", flag.ContinueOnError)
		home := fs.String("home", "", "chain data directory (offline status)")
		rpc := fs.String("rpc", "", "live node RPC base URL (e.g. http://127.0.0.1:26657)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*rpc) != "" {
			var status chain.NodeStatus
			if err := rpcGetJSON(*rpc, "/status", &status); err != nil {
				return err
			}
			return printJSON(status)
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("node status requires --home or --rpc")
		}
		node, err := chain.OpenNode(*home)
		if err != nil {
			return err
		}
		status, err := node.Status()
		if err != nil {
			return err
		}
		return printJSON(status)

	case "verify":
		fs := flag.NewFlagSet("node verify", flag.ContinueOnError)
		home := fs.String("home", "", "chain data directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("node verify requires --home")
		}
		report, err := chain.VerifyChain(*home)
		if err != nil {
			return err
		}
		return printJSON(report)

	case "snapshot":
		return runNodeSnapshot(args[1:])

	case "sync-snapshot":
		fs := flag.NewFlagSet("node sync-snapshot", flag.ContinueOnError)
		rpc := fs.String("rpc", "", "live peer RPC base URL (e.g. http://127.0.0.1:26657)")
		home := fs.String("home", "", "new local node data directory to bootstrap")
		heightFlag := fs.Int64("height", -1, "optional specific snapshot height (-1 for latest)")
		keyPath := fs.String("key", "", "optional existing Ed25519 key file for this node")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*rpc) == "" || strings.TrimSpace(*home) == "" {
			return errors.New("node sync-snapshot requires --rpc and --home")
		}
		var genesis chain.GenesisConfig
		if err := rpcGetJSON(*rpc, "/genesis", &genesis); err != nil {
			return fmt.Errorf("fetch genesis from %s: %w", *rpc, err)
		}
		snapPath := "/snapshot"
		if *heightFlag >= 0 {
			snapPath = fmt.Sprintf("/snapshot?height=%d", *heightFlag)
		}
		var snap chain.StateSnapshot
		if err := rpcGetJSON(*rpc, snapPath, &snap); err != nil {
			return fmt.Errorf("fetch snapshot from %s: %w", *rpc, err)
		}
		if err := chain.VerifySnapshot(snap, genesis.ChainID, snap.GenesisHash); err != nil {
			return fmt.Errorf("snapshot cryptographic verification failed: %w", err)
		}
		var kp chain.KeyPair
		var err error
		if strings.TrimSpace(*keyPath) != "" {
			kp, err = chain.LoadKeyFile(*keyPath)
		} else {
			kp, err = chain.GenerateKeyPair("state-synced-node")
		}
		if err != nil {
			return err
		}
		st, err := chain.RestoreSnapshot(*home, genesis, snap, kp)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"synced":        true,
			"home":          st.Home,
			"chain_id":      snap.ChainID,
			"height":        snap.Height,
			"block_hash":    snap.BlockHash,
			"state_root":    snap.StateRoot,
			"snapshot_hash": snap.SnapshotHash,
			"node_address":  kp.Address,
		})

	default:
		return errors.New("usage: 0aid node <init|start|status|verify|snapshot|sync-snapshot> [flags]")
	}
}

func runTx(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: 0aid tx <transfer|validator-update|gov-propose|gov-vote|gov-tally|gov-execute|attest|appeal-attestation|finalize-attestation|resolve-appeal|register-service|propose-release|activate-release|retire-service> [flags]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("tx "+sub, flag.ContinueOnError)
	keyPath := fs.String("key", "", "sender Ed25519 key file path")
	chainID := fs.String("chain-id", "", "chain ID (auto-detected when --rpc is set)")
	nonceFlag := fs.Int64("nonce", -1, "sender account nonce (-1 auto-fetches from --rpc)")
	fee := fs.Uint64("fee", 0, "transaction fee in base denom")
	rpc := fs.String("rpc", "", "node RPC base URL to submit tx")
	commit := fs.Bool("commit", false, "request immediate block commit on RPC submit")
	out := fs.String("out", "", "optional path to write signed tx json")

	var (
		to                  *string
		amount              *uint64
		memo                *string
		valID               *string
		moniker             *string
		pubKey              *string
		votingPower         *uint64
		selfBond            *uint64
		active              *bool
		title               *string
		description         *string
		category            *string
		house               *string
		deposit             *uint64
		proposalID          *uint64
		option              *string
		attestationID       *string
		serviceID           *string
		releaseVersion      *string
		artifactDigest      *string
		verdict             *string
		notes               *string
		bond                *uint64
		actionType          *string
		paramProposalBond   *uint64
		paramMinSelfBond    *uint64
		paramMinAuditorBond *uint64
		paramAppealWindow   *uint64
		recipient           *string
		reason              *string
		signersCSV          *string
		policyDigest        *string
		receiptID           *string
		svcName             *string
		repoURL             *string
		metadataDigest      *string
		version             *string
		uphold              *bool
	)

	switch sub {
	case "transfer":
		to = fs.String("to", "", "recipient 0ai1 address")
		amount = fs.Uint64("amount", 0, "amount in base denom")
		memo = fs.String("memo", "", "optional memo")
	case "validator-update":
		valID = fs.String("id", "", "validator ID")
		moniker = fs.String("moniker", "", "validator moniker")
		pubKey = fs.String("pub-key", "", "validator Ed25519 public key hex (defaults to sender pubkey)")
		votingPower = fs.Uint64("voting-power", 10, "validator voting power")
		selfBond = fs.Uint64("self-bond", chain.DefaultMinSelfBond, "validator self-bond in base denom")
		active = fs.Bool("active", true, "validator active status")
	case "gov-propose":
		title = fs.String("title", "", "proposal title")
		description = fs.String("description", "", "proposal description")
		category = fs.String("category", "general", "proposal category")
		house = fs.String("house", chain.HouseTokenHouse, "governance house (token_house|safety_council)")
		deposit = fs.Uint64("deposit", chain.DefaultProposalBond, "proposal deposit in base denom")
		actionType = fs.String("action", "", "optional executable action (param_update|treasury_spend|emergency_pause|emergency_unpause|signer_rotation)")
		paramProposalBond = fs.Uint64("param-proposal-bond", 0, "param_update: new proposal_bond")
		paramMinSelfBond = fs.Uint64("param-min-self-bond", 0, "param_update: new min_self_bond")
		paramMinAuditorBond = fs.Uint64("param-min-auditor-bond", 0, "param_update: new min_auditor_bond")
		paramAppealWindow = fs.Uint64("param-appeal-window", 0, "param_update: new appeal_window_blocks")
		recipient = fs.String("recipient", "", "treasury_spend: recipient 0ai1 address")
		amount = fs.Uint64("amount", 0, "treasury_spend: disbursement amount in base denom")
		reason = fs.String("reason", "", "treasury_spend: disbursement reason")
		signersCSV = fs.String("signers", "", "signer_rotation: comma-separated signer IDs")
		policyDigest = fs.String("policy-digest", "", "signer_rotation: checkpoint signer policy digest")
		receiptID = fs.String("receipt-id", "", "signer_rotation: rotation receipt ID")
	case "gov-vote":
		proposalID = fs.Uint64("proposal-id", 0, "proposal ID")
		option = fs.String("option", "", "vote option (yes|no|abstain|veto)")
		house = fs.String("house", "", "governance house (optional)")
	case "gov-tally":
		proposalID = fs.Uint64("proposal-id", 0, "proposal ID")
	case "gov-execute":
		proposalID = fs.Uint64("proposal-id", 0, "passed proposal ID to execute on-chain")
	case "register-service":
		serviceID = fs.String("id", "", "unique governed service ID")
		svcName = fs.String("name", "", "human-readable service name")
		repoURL = fs.String("repo-url", "", "optional repository URL")
		metadataDigest = fs.String("metadata-digest", "", "optional safety metadata digest")
	case "propose-release":
		serviceID = fs.String("service", "", "governed service ID")
		version = fs.String("version", "", "release version")
		artifactDigest = fs.String("digest", "", "release artifact digest")
	case "activate-release":
		serviceID = fs.String("service", "", "governed service ID")
		version = fs.String("version", "", "release version")
	case "retire-service":
		serviceID = fs.String("id", "", "governed service ID")
		reason = fs.String("reason", "", "retirement reason")
	case "appeal-attestation":
		attestationID = fs.String("id", "", "attestation ID to appeal")
		reason = fs.String("reason", "", "appeal reason")
		bond = fs.Uint64("bond", chain.DefaultMinAuditorBond, "appeal bond in base denom")
	case "finalize-attestation":
		attestationID = fs.String("id", "", "attestation ID to finalize")
	case "resolve-appeal":
		attestationID = fs.String("id", "", "appealed attestation ID")
		uphold = fs.Bool("uphold", false, "true to uphold appeal (revoke attestation), false to reject appeal (finalize)")
		notes = fs.String("notes", "", "resolution notes")
	case "attest":
		attestationID = fs.String("id", "", "unique attestation ID")
		serviceID = fs.String("service", "", "governed service ID")
		releaseVersion = fs.String("release", "", "release version")
		artifactDigest = fs.String("digest", "", "artifact digest (e.g. sha256:...)")
		verdict = fs.String("verdict", chain.VerdictPass, "attestation verdict (pass|fail|conditional)")
		notes = fs.String("notes", "", "optional auditor notes")
		bond = fs.Uint64("bond", chain.DefaultMinAuditorBond, "auditor bond in base denom")
	default:
		return errors.New("usage: 0aid tx <transfer|validator-update|gov-propose|gov-vote|gov-tally|gov-execute|attest|appeal-attestation|finalize-attestation|resolve-appeal|register-service|propose-release|activate-release|retire-service> [flags]")
	}

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if strings.TrimSpace(*keyPath) == "" {
		return fmt.Errorf("tx %s requires --key", sub)
	}
	kp, err := chain.LoadKeyFile(*keyPath)
	if err != nil {
		return err
	}

	resolvedChainID := strings.TrimSpace(*chainID)
	var resolvedNonce uint64
	if *nonceFlag >= 0 {
		resolvedNonce = uint64(*nonceFlag)
	} else if strings.TrimSpace(*rpc) != "" {
		var acc chain.Account
		if err := rpcGetJSON(*rpc, "/account?address="+url.QueryEscape(kp.Address), &acc); err != nil {
			return fmt.Errorf("fetch sender nonce from rpc: %w", err)
		}
		resolvedNonce = acc.Nonce
	}
	if resolvedChainID == "" {
		if strings.TrimSpace(*rpc) != "" {
			var st chain.NodeStatus
			if err := rpcGetJSON(*rpc, "/status", &st); err != nil {
				return fmt.Errorf("fetch chain_id from rpc: %w", err)
			}
			resolvedChainID = st.ChainID
		} else {
			resolvedChainID = chain.DefaultChainID
		}
	}

	var txType string
	var payload any
	switch sub {
	case "transfer":
		txType = chain.TxTypeTransfer
		payload = chain.TransferPayload{To: *to, Amount: *amount, Memo: *memo}
	case "validator-update":
		txType = chain.TxTypeValidatorUpdate
		payload = chain.ValidatorUpdatePayload{
			ValidatorID: *valID,
			Moniker:     *moniker,
			PubKey:      *pubKey,
			VotingPower: *votingPower,
			SelfBond:    *selfBond,
			Active:      *active,
		}
	case "gov-propose":
		txType = chain.TxTypeGovPropose
		var action *chain.GovernanceAction
		if act := strings.TrimSpace(*actionType); act != "" {
			action = &chain.GovernanceAction{
				Type:         act,
				Recipient:    *recipient,
				Amount:       *amount,
				Reason:       *reason,
				Signers:      splitCSV(*signersCSV),
				PolicyDigest: *policyDigest,
				ReceiptID:    *receiptID,
			}
			if *paramProposalBond > 0 {
				v := *paramProposalBond
				action.ProposalBond = &v
			}
			if *paramMinSelfBond > 0 {
				v := *paramMinSelfBond
				action.MinSelfBond = &v
			}
			if *paramMinAuditorBond > 0 {
				v := *paramMinAuditorBond
				action.MinAuditorBond = &v
			}
			if *paramAppealWindow > 0 {
				v := *paramAppealWindow
				action.AppealWindowBlocks = &v
			}
		}
		payload = chain.GovProposePayload{
			Title:       *title,
			Description: *description,
			Category:    *category,
			House:       *house,
			Deposit:     *deposit,
			Action:      action,
		}
	case "gov-vote":
		txType = chain.TxTypeGovVote
		payload = chain.GovVotePayload{
			ProposalID: *proposalID,
			Option:     *option,
			House:      *house,
		}
	case "gov-tally":
		txType = chain.TxTypeGovTally
		payload = chain.GovTallyPayload{ProposalID: *proposalID}
	case "gov-execute":
		txType = chain.TxTypeGovExecute
		payload = chain.GovExecutePayload{ProposalID: *proposalID}
	case "register-service":
		txType = chain.TxTypeRegisterService
		payload = chain.RegisterServicePayload{
			ServiceID:      *serviceID,
			Name:           *svcName,
			RepoURL:        *repoURL,
			MetadataDigest: *metadataDigest,
		}
	case "propose-release":
		txType = chain.TxTypeProposeRelease
		payload = chain.ProposeReleasePayload{
			ServiceID:      *serviceID,
			Version:        *version,
			ArtifactDigest: *artifactDigest,
		}
	case "activate-release":
		txType = chain.TxTypeActivateRelease
		payload = chain.ActivateReleasePayload{
			ServiceID: *serviceID,
			Version:   *version,
		}
	case "retire-service":
		txType = chain.TxTypeRetireService
		payload = chain.RetireServicePayload{
			ServiceID: *serviceID,
			Reason:    *reason,
		}
	case "appeal-attestation":
		txType = chain.TxTypeAppealAttestation
		payload = chain.AppealAttestationPayload{
			AttestationID: *attestationID,
			Reason:        *reason,
			Bond:          *bond,
		}
	case "finalize-attestation":
		txType = chain.TxTypeFinalizeAttestation
		payload = chain.FinalizeAttestationPayload{
			AttestationID: *attestationID,
		}
	case "resolve-appeal":
		txType = chain.TxTypeResolveAppeal
		payload = chain.ResolveAppealPayload{
			AttestationID:   *attestationID,
			Uphold:          *uphold,
			ResolutionNotes: *notes,
		}
	case "attest":
		txType = chain.TxTypeAttestationSubmit
		payload = chain.AttestationSubmitPayload{
			AttestationID:  *attestationID,
			ServiceID:      *serviceID,
			ReleaseVersion: *releaseVersion,
			ArtifactDigest: *artifactDigest,
			Verdict:        *verdict,
			Notes:          *notes,
			Bond:           *bond,
		}
	}

	tx, err := chain.NewSignedTx(resolvedChainID, txType, resolvedNonce, *fee, payload, kp)
	if err != nil {
		return err
	}

	if strings.TrimSpace(*out) != "" {
		raw, err := json.MarshalIndent(tx, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(filepath.Clean(*out), raw, 0o644); err != nil {
			return err
		}
	}

	if strings.TrimSpace(*rpc) != "" {
		endpoint := "/tx"
		if *commit {
			endpoint = "/tx?commit=true"
		}
		var resp map[string]any
		if err := rpcPostJSON(*rpc, endpoint, tx, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	}
	return printJSON(tx)
}

func rpcHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

func rpcGetJSON(baseURL, path string, dest any) error {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + path
	resp, err := rpcHTTPClient().Get(endpoint)
	if err != nil {
		return fmt.Errorf("rpc GET %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read rpc response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("rpc GET %s failed (%d): %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode rpc response: %w", err)
	}
	return nil
}

func rpcPostJSON(baseURL, path string, payload any, dest any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + path
	resp, err := rpcHTTPClient().Post(endpoint, "application/json", bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("rpc POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read rpc response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("rpc POST %s failed (%d): %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode rpc response: %w", err)
	}
	return nil
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func runNodeSnapshot(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: 0aid node snapshot <create|verify|restore> [flags]")
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("node snapshot create", flag.ContinueOnError)
		home := fs.String("home", "", "chain data directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("node snapshot create requires --home")
		}
		node, err := chain.OpenNode(*home)
		if err != nil {
			return err
		}
		snap, path, err := node.CreateAndSaveSnapshot()
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"created":       true,
			"height":        snap.Height,
			"block_hash":    snap.BlockHash,
			"state_root":    snap.StateRoot,
			"snapshot_hash": snap.SnapshotHash,
			"signer":        snap.SignerAddress,
			"path":          path,
		})

	case "verify":
		fs := flag.NewFlagSet("node snapshot verify", flag.ContinueOnError)
		file := fs.String("file", "", "snapshot json file path")
		genesisPath := fs.String("genesis", "", "optional genesis.json path to verify chain_id")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*file) == "" {
			return errors.New("node snapshot verify requires --file")
		}
		snap, err := chain.LoadSnapshotFile(*file)
		if err != nil {
			return err
		}
		expectedChainID := ""
		if strings.TrimSpace(*genesisPath) != "" {
			var g chain.GenesisConfig
			if err := readJSONFile(*genesisPath, &g); err != nil {
				return err
			}
			expectedChainID = g.ChainID
		}
		if err := chain.VerifySnapshot(snap, expectedChainID, ""); err != nil {
			return err
		}
		return printJSON(map[string]any{
			"valid":         true,
			"chain_id":      snap.ChainID,
			"height":        snap.Height,
			"block_hash":    snap.BlockHash,
			"state_root":    snap.StateRoot,
			"snapshot_hash": snap.SnapshotHash,
			"signer":        snap.SignerAddress,
		})

	case "restore":
		fs := flag.NewFlagSet("node snapshot restore", flag.ContinueOnError)
		file := fs.String("file", "", "snapshot json file path")
		home := fs.String("home", "", "new local node data directory")
		genesisPath := fs.String("genesis", "", "genesis.json file path")
		keyPath := fs.String("key", "", "optional existing Ed25519 key file")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*file) == "" || strings.TrimSpace(*home) == "" || strings.TrimSpace(*genesisPath) == "" {
			return errors.New("node snapshot restore requires --file, --home, and --genesis")
		}
		snap, err := chain.LoadSnapshotFile(*file)
		if err != nil {
			return err
		}
		var g chain.GenesisConfig
		if err := readJSONFile(*genesisPath, &g); err != nil {
			return err
		}
		var kp chain.KeyPair
		if strings.TrimSpace(*keyPath) != "" {
			kp, err = chain.LoadKeyFile(*keyPath)
		} else {
			kp, err = chain.GenerateKeyPair("restored-node")
		}
		if err != nil {
			return err
		}
		st, err := chain.RestoreSnapshot(*home, g, snap, kp)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"restored":      true,
			"home":          st.Home,
			"chain_id":      snap.ChainID,
			"height":        snap.Height,
			"block_hash":    snap.BlockHash,
			"state_root":    snap.StateRoot,
			"snapshot_hash": snap.SnapshotHash,
			"node_address":  kp.Address,
		})

	default:
		return errors.New("usage: 0aid node snapshot <create|verify|restore> [flags]")
	}
}
