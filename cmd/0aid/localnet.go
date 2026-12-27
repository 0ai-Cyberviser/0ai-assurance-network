package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/0ai-Cyberviser/0ai-assurance-network/internal/chain"
	"github.com/0ai-Cyberviser/0ai-assurance-network/internal/project"
)

// LocalnetNodeSpec describes one validator node in an initialized multi-validator localnet.
type LocalnetNodeSpec struct {
	ID          string   `json:"id"`
	Moniker     string   `json:"moniker"`
	Address     string   `json:"address"`
	PubKey      string   `json:"pub_key"`
	VotingPower uint64   `json:"voting_power"`
	Home        string   `json:"home"`
	RPCAddr     string   `json:"rpc_addr"`
	P2PAddr     string   `json:"p2p_addr"`
	P2PURL      string   `json:"p2p_url"`
	Peers       []string `json:"peers"`
}

// LocalnetManifest is written to <home>/localnet.json by "0aid localnet init".
type LocalnetManifest struct {
	ChainID           string             `json:"chain_id"`
	BaseDenom         string             `json:"base_denom"`
	GenesisHash       string             `json:"genesis_hash"`
	StateRoot         string             `json:"state_root"`
	TotalVotingPower  uint64             `json:"total_voting_power"`
	QuorumVotingPower uint64             `json:"quorum_voting_power"`
	Validators        []LocalnetNodeSpec `json:"validators"`
}

func runLocalnet(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: 0aid localnet <init|status|verify> [flags]")
	}
	switch args[0] {
	case "init":
		fs := flag.NewFlagSet("localnet init", flag.ContinueOnError)
		home := fs.String("home", "", "localnet root directory")
		root := fs.String("root", "", "optional repository root containing config/genesis and config/network-topology.json")
		chainID := fs.String("chain-id", "", "override chain ID")
		count := fs.Int("validators", 7, "number of validators to initialize")
		baseRPCPort := fs.Int("base-rpc-port", 26657, "base localhost RPC port (increments by 1000 per validator)")
		baseP2PPort := fs.Int("base-p2p-port", 26656, "base localhost P2P port (increments by 1000 per validator)")
		initialBalance := fs.Uint64("initial-balance", chain.DefaultInitialBalance, "initial balance per validator in base denom")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("localnet init requires --home")
		}
		if *count < 1 || *count > 21 {
			return errors.New("localnet init --validators must be between 1 and 21")
		}

		manifest, err := initLocalnet(*home, *root, *chainID, *count, *baseRPCPort, *baseP2PPort, *initialBalance)
		if err != nil {
			return err
		}
		return printJSON(manifest)

	case "status":
		fs := flag.NewFlagSet("localnet status", flag.ContinueOnError)
		home := fs.String("home", "", "localnet root directory")
		offline := fs.Bool("offline", false, "read status directly from disk instead of live RPC")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("localnet status requires --home")
		}
		manifest, err := loadLocalnetManifest(*home)
		if err != nil {
			return err
		}
		results := make([]map[string]any, 0, len(manifest.Validators))
		for _, v := range manifest.Validators {
			entry := map[string]any{"id": v.ID, "rpc_addr": v.RPCAddr}
			if !*offline {
				var st chain.NodeStatus
				if err := rpcGetJSON("http://"+v.RPCAddr, "/status", &st); err == nil {
					entry["online"] = true
					entry["status"] = st
					results = append(results, entry)
					continue
				}
			}
			node, err := chain.OpenNode(v.Home)
			if err != nil {
				entry["online"] = false
				entry["error"] = err.Error()
			} else if st, err := node.Status(); err != nil {
				entry["online"] = false
				entry["error"] = err.Error()
			} else {
				entry["online"] = false
				entry["status"] = st
			}
			results = append(results, entry)
		}
		return printJSON(map[string]any{
			"chain_id":     manifest.ChainID,
			"genesis_hash": manifest.GenesisHash,
			"validators":   results,
		})

	case "verify":
		fs := flag.NewFlagSet("localnet verify", flag.ContinueOnError)
		home := fs.String("home", "", "localnet root directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*home) == "" {
			return errors.New("localnet verify requires --home")
		}
		manifest, err := loadLocalnetManifest(*home)
		if err != nil {
			return err
		}
		reports := make([]map[string]any, 0, len(manifest.Validators))
		allValid := true
		for _, v := range manifest.Validators {
			rep, err := chain.VerifyChain(v.Home)
			if err != nil {
				allValid = false
				reports = append(reports, map[string]any{
					"id":    v.ID,
					"valid": false,
					"error": err.Error(),
				})
				continue
			}
			reports = append(reports, map[string]any{
				"id":     v.ID,
				"valid":  rep.Valid,
				"report": rep,
			})
		}
		if err := printJSON(map[string]any{
			"all_valid":    allValid,
			"chain_id":     manifest.ChainID,
			"genesis_hash": manifest.GenesisHash,
			"validators":   reports,
		}); err != nil {
			return err
		}
		if !allValid {
			return errors.New("one or more localnet validators failed chain verification")
		}
		return nil

	default:
		return errors.New("usage: 0aid localnet <init|status|verify> [flags]")
	}
}

func initLocalnet(home, root, chainIDOverride string, count, baseRPCPort, baseP2PPort int, initialBalance uint64) (LocalnetManifest, error) {
	cleanHome := filepath.Clean(home)
	if err := os.MkdirAll(cleanHome, 0o755); err != nil {
		return LocalnetManifest{}, fmt.Errorf("create localnet dir: %w", err)
	}

	chainID := chain.DefaultChainID
	baseDenom := chain.DefaultBaseDenom
	displayDenom := chain.DefaultDisplayDenom
	proposalBond := chain.DefaultProposalBond
	minSelfBond := chain.DefaultMinSelfBond
	minAuditorBond := chain.DefaultMinAuditorBond

	type topoVal struct {
		id      string
		moniker string
		power   uint64
	}
	var topoVals []topoVal

	if strings.TrimSpace(root) != "" {
		bundle, err := project.LoadBundle(root)
		if err != nil {
			return LocalnetManifest{}, fmt.Errorf("load project config bundle from %s: %w", root, err)
		}
		if bundle.Genesis.ChainID != "" {
			chainID = bundle.Genesis.ChainID
		}
		if bundle.Genesis.Denoms.Base != "" {
			baseDenom = bundle.Genesis.Denoms.Base
		}
		if bundle.Genesis.Denoms.Display != "" {
			displayDenom = bundle.Genesis.Denoms.Display
		}
		if v, err := chain.ParseCoinAmount(bundle.Genesis.Governance.ProposalBond, baseDenom); err == nil && v > 0 {
			proposalBond = v
		}
		if v, err := chain.ParseCoinAmount(bundle.Genesis.Staking.MinimumSelfBond, baseDenom); err == nil && v > 0 {
			minSelfBond = v
		}
		if v, err := chain.ParseCoinAmount(bundle.Genesis.Attest.MinimumAuditorBond, baseDenom); err == nil && v > 0 {
			minAuditorBond = v
		}
		for _, v := range bundle.Topology.Validators {
			power := uint64(10)
			if v.VotingPower > 0 {
				power = uint64(v.VotingPower)
			}
			topoVals = append(topoVals, topoVal{id: v.ID, moniker: v.Moniker, power: power})
		}
	}

	if strings.TrimSpace(chainIDOverride) != "" {
		chainID = strings.TrimSpace(chainIDOverride)
	}

	keys := make([]chain.KeyPair, count)
	genesisVals := make([]chain.Validator, count)
	genesisAccounts := make([]chain.GenesisAccount, 0, count+1)
	genesisAccounts = append(genesisAccounts, chain.GenesisAccount{
		Address: chain.TreasuryAddress,
		Balance: 100_000_000_000,
	})
	nodeSpecs := make([]LocalnetNodeSpec, count)

	var totalPower uint64
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("val-%d", i+1)
		moniker := fmt.Sprintf("validator-%d", i+1)
		power := uint64(10)
		if i < len(topoVals) {
			if topoVals[i].id != "" {
				id = topoVals[i].id
			}
			if topoVals[i].moniker != "" {
				moniker = topoVals[i].moniker
			}
			power = topoVals[i].power
		}

		kp, err := chain.GenerateKeyPair(moniker)
		if err != nil {
			return LocalnetManifest{}, err
		}
		keys[i] = kp
		totalPower += power

		genesisVals[i] = chain.Validator{
			ID:          id,
			Moniker:     moniker,
			Address:     kp.Address,
			PubKey:      kp.PubKeyHex(),
			VotingPower: power,
			SelfBond:    minSelfBond,
			Active:      true,
		}
		genesisAccounts = append(genesisAccounts, chain.GenesisAccount{
			Address:    kp.Address,
			Balance:    initialBalance,
			Reputation: 10,
		})

		rpcPort := baseRPCPort + i*1000
		p2pPort := baseP2PPort + i*1000
		nodeSpecs[i] = LocalnetNodeSpec{
			ID:          id,
			Moniker:     moniker,
			Address:     kp.Address,
			PubKey:      kp.PubKeyHex(),
			VotingPower: power,
			Home:        filepath.Join(cleanHome, id),
			RPCAddr:     fmt.Sprintf("127.0.0.1:%d", rpcPort),
			P2PAddr:     fmt.Sprintf("127.0.0.1:%d", p2pPort),
			P2PURL:      fmt.Sprintf("http://127.0.0.1:%d", p2pPort),
		}
	}

	// Populate peer lists (every node connects to all other validators).
	for i := range nodeSpecs {
		peers := make([]string, 0, count-1)
		for j := range nodeSpecs {
			if i == j {
				continue
			}
			peers = append(peers, nodeSpecs[j].P2PURL)
		}
		nodeSpecs[i].Peers = peers
	}

	genesis := chain.GenesisConfig{
		ChainID:        chainID,
		GenesisTime:    time.Now().UTC().Format(time.RFC3339Nano),
		BaseDenom:      baseDenom,
		DisplayDenom:   displayDenom,
		ProposalBond:   proposalBond,
		MinSelfBond:    minSelfBond,
		MinAuditorBond: minAuditorBond,
		Accounts:       genesisAccounts,
		Validators:     genesisVals,
	}

	// Build ONE shared genesis block 0 signed by val-1 so every validator has the exact same genesis_hash.
	state, err := chain.NewStateFromGenesis(genesis)
	if err != nil {
		return LocalnetManifest{}, err
	}
	stateRoot, err := state.StateRoot()
	if err != nil {
		return LocalnetManifest{}, err
	}
	genesisBlock := chain.Block{
		Header: chain.BlockHeader{
			Height:    0,
			ChainID:   genesis.ChainID,
			Timestamp: genesis.GenesisTime,
			PrevHash:  chain.ZeroHash,
			StateRoot: stateRoot,
		},
		Transactions: []chain.Transaction{},
	}
	if err := genesisBlock.Sign(keys[0]); err != nil {
		return LocalnetManifest{}, fmt.Errorf("sign shared genesis block: %w", err)
	}

	for i, spec := range nodeSpecs {
		if _, _, err := chain.InitStoreWithGenesisBlock(spec.Home, genesis, genesisBlock, keys[i]); err != nil {
			return LocalnetManifest{}, fmt.Errorf("init validator %s: %w", spec.ID, err)
		}
	}

	manifest := LocalnetManifest{
		ChainID:           genesis.ChainID,
		BaseDenom:         genesis.BaseDenom,
		GenesisHash:       genesisBlock.Hash,
		StateRoot:         stateRoot,
		TotalVotingPower:  totalPower,
		QuorumVotingPower: chain.QuorumVotingPower(totalPower),
		Validators:        nodeSpecs,
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return LocalnetManifest{}, err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(cleanHome, "localnet.json"), raw, 0o644); err != nil {
		return LocalnetManifest{}, err
	}
	return manifest, nil
}

func loadLocalnetManifest(home string) (LocalnetManifest, error) {
	raw, err := os.ReadFile(filepath.Join(filepath.Clean(home), "localnet.json"))
	if err != nil {
		return LocalnetManifest{}, fmt.Errorf("read localnet.json: %w", err)
	}
	var m LocalnetManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return LocalnetManifest{}, fmt.Errorf("parse localnet.json: %w", err)
	}
	return m, nil
}
