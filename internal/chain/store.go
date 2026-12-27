package chain

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	genesisFileName = "genesis.json"
	nodeKeyFileName = "node_key.json"
	blocksFileName  = "blocks.jsonl"
	stateFileName   = "state.json"
)

// Store manages durable on-disk storage for genesis, node keys, append-only blocks, and state snapshots.
type Store struct {
	Home string
}

// VerifyReport summarizes the outcome of a full cryptographic chain replay from genesis.
type VerifyReport struct {
	Valid             bool   `json:"valid"`
	ChainID           string `json:"chain_id"`
	BlocksVerified    int    `json:"blocks_verified"`
	TransactionsTotal int    `json:"transactions_total"`
	TipHeight         uint64 `json:"tip_height"`
	TipHash           string `json:"tip_hash"`
	StateRoot         string `json:"state_root"`
}

// NewStore returns a Store pointing at home.
func NewStore(home string) *Store {
	return &Store{Home: filepath.Clean(home)}
}

func (st *Store) GenesisPath() string { return filepath.Join(st.Home, genesisFileName) }
func (st *Store) NodeKeyPath() string { return filepath.Join(st.Home, nodeKeyFileName) }
func (st *Store) BlocksPath() string  { return filepath.Join(st.Home, blocksFileName) }
func (st *Store) StatePath() string   { return filepath.Join(st.Home, stateFileName) }

// InitStore creates a new chain directory, persists genesis & node key, and commits signed genesis block 0.
func InitStore(home string, genesis GenesisConfig, proposer KeyPair) (*Store, *ChainState, Block, error) {
	st := NewStore(home)
	if _, err := os.Stat(st.GenesisPath()); err == nil {
		return nil, nil, Block{}, fmt.Errorf("chain home %s is already initialized (%s exists)", st.Home, genesisFileName)
	}
	if err := os.MkdirAll(st.Home, 0o755); err != nil {
		return nil, nil, Block{}, fmt.Errorf("create chain home: %w", err)
	}

	state, err := NewStateFromGenesis(genesis)
	if err != nil {
		return nil, nil, Block{}, err
	}
	stateRoot, err := state.StateRoot()
	if err != nil {
		return nil, nil, Block{}, err
	}

	genesisBlock := Block{
		Header: BlockHeader{
			Height:    0,
			ChainID:   genesis.ChainID,
			Timestamp: genesis.GenesisTime,
			PrevHash:  ZeroHash,
			StateRoot: stateRoot,
		},
		Transactions: []Transaction{},
	}
	if err := genesisBlock.Sign(proposer); err != nil {
		return nil, nil, Block{}, fmt.Errorf("sign genesis block: %w", err)
	}
	state.Height = 0
	state.LastBlockHash = genesisBlock.Hash

	if err := SaveKeyFile(st.NodeKeyPath(), proposer); err != nil {
		return nil, nil, Block{}, err
	}
	if err := writeJSONAtomic(st.GenesisPath(), genesis, 0o644); err != nil {
		return nil, nil, Block{}, err
	}
	if err := st.AppendBlock(genesisBlock, state); err != nil {
		return nil, nil, Block{}, err
	}
	return st, state, genesisBlock, nil
}

// InitStoreWithGenesisBlock initializes a validator's chain directory using a pre-signed shared genesis block 0
// (used for multi-validator localnets where every node must share the exact same genesis_hash).
func InitStoreWithGenesisBlock(home string, genesis GenesisConfig, genesisBlock Block, nodeKey KeyPair) (*Store, *ChainState, error) {
	st := NewStore(home)
	if _, err := os.Stat(st.GenesisPath()); err == nil {
		return nil, nil, fmt.Errorf("chain home %s is already initialized (%s exists)", st.Home, genesisFileName)
	}
	if err := os.MkdirAll(st.Home, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create chain home: %w", err)
	}
	if err := genesisBlock.VerifyIntegrity(); err != nil {
		return nil, nil, fmt.Errorf("invalid shared genesis block: %w", err)
	}
	state, err := NewStateFromGenesis(genesis)
	if err != nil {
		return nil, nil, err
	}
	stateRoot, err := state.StateRoot()
	if err != nil {
		return nil, nil, err
	}
	if genesisBlock.Header.Height != 0 || genesisBlock.Header.PrevHash != ZeroHash || genesisBlock.Header.StateRoot != stateRoot {
		return nil, nil, errors.New("shared genesis block header does not match genesis state")
	}
	state.Height = 0
	state.LastBlockHash = genesisBlock.Hash

	if err := SaveKeyFile(st.NodeKeyPath(), nodeKey); err != nil {
		return nil, nil, err
	}
	if err := writeJSONAtomic(st.GenesisPath(), genesis, 0o644); err != nil {
		return nil, nil, err
	}
	if err := st.AppendBlock(genesisBlock, state); err != nil {
		return nil, nil, err
	}
	return st, state, nil
}

// OpenStore loads an existing chain directory, cryptographically replays and verifies every block,
// and returns the verified Store, ChainState, Blocks, and node KeyPair.
func OpenStore(home string) (*Store, *ChainState, []Block, KeyPair, error) {
	st := NewStore(home)
	kp, err := LoadKeyFile(st.NodeKeyPath())
	if err != nil {
		return nil, nil, nil, KeyPair{}, fmt.Errorf("load node key: %w", err)
	}
	state, blocks, _, err := ReplayAndVerify(st.Home)
	if err != nil {
		return nil, nil, nil, KeyPair{}, err
	}
	return st, state, blocks, kp, nil
}

// LoadGenesis reads genesis.json from the store.
func (st *Store) LoadGenesis() (GenesisConfig, error) {
	raw, err := os.ReadFile(st.GenesisPath())
	if err != nil {
		return GenesisConfig{}, fmt.Errorf("read genesis: %w", err)
	}
	var g GenesisConfig
	if err := json.Unmarshal(raw, &g); err != nil {
		return GenesisConfig{}, fmt.Errorf("parse genesis: %w", err)
	}
	return g, nil
}

// LoadBlocks reads all committed blocks from blocks.jsonl in height order.
func (st *Store) LoadBlocks() ([]Block, error) {
	f, err := os.Open(st.BlocksPath())
	if err != nil {
		return nil, fmt.Errorf("open block log: %w", err)
	}
	defer f.Close()

	var blocks []Block
	scanner := bufio.NewScanner(f)
	// Allow up to 16 MiB per block line.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var b Block
		if err := json.Unmarshal([]byte(line), &b); err != nil {
			return nil, fmt.Errorf("parse block log line %d: %w", lineNo, err)
		}
		blocks = append(blocks, b)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan block log: %w", err)
	}
	return blocks, nil
}

// AppendBlock durably appends a block to blocks.jsonl (with fsync) and atomically updates state.json.
func (st *Store) AppendBlock(block Block, state *ChainState) error {
	line, err := CanonicalJSON(block)
	if err != nil {
		return fmt.Errorf("marshal block %d: %w", block.Header.Height, err)
	}
	line = append(line, '\n')

	f, err := os.OpenFile(st.BlocksPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open block log for append: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("write block %d: %w", block.Header.Height, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("fsync block log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close block log: %w", err)
	}

	if err := writeJSONAtomic(st.StatePath(), state, 0o644); err != nil {
		return fmt.Errorf("persist state snapshot: %w", err)
	}
	return nil
}

// ReplayAndVerify replays every block from genesis.json through blocks.jsonl and verifies all
// block hashes, prev_hash links, Merkle tx roots, Ed25519 signatures, transaction executions, and state roots.
func ReplayAndVerify(home string) (*ChainState, []Block, *VerifyReport, error) {
	st := NewStore(home)
	genesis, err := st.LoadGenesis()
	if err != nil {
		return nil, nil, nil, err
	}
	blocks, err := st.LoadBlocks()
	if err != nil {
		return nil, nil, nil, err
	}
	if len(blocks) == 0 {
		return nil, nil, nil, errors.New("block log is empty (missing genesis block 0)")
	}

	var state *ChainState
	var startIdx int
	var baseHeight uint64
	var prevHash string
	txCount := 0

	if _, statErr := os.Stat(st.SnapshotAnchorPath()); statErr == nil {
		anchor, err := LoadSnapshotFile(st.SnapshotAnchorPath())
		if err != nil {
			return nil, nil, nil, fmt.Errorf("load snapshot anchor: %w", err)
		}
		if err := VerifySnapshot(anchor, genesis.ChainID, anchor.GenesisHash); err != nil {
			return nil, nil, nil, fmt.Errorf("verify snapshot anchor: %w", err)
		}
		if blocks[0].Header.Height != anchor.Height || blocks[0].Hash != anchor.BlockHash {
			return nil, nil, nil, fmt.Errorf("block log start (%d/%s) does not match snapshot anchor (%d/%s)",
				blocks[0].Header.Height, blocks[0].Hash, anchor.Height, anchor.BlockHash)
		}
		state = anchor.State.Clone()
		state.Height = anchor.Height
		state.LastBlockHash = anchor.BlockHash
		baseHeight = anchor.Height
		prevHash = anchor.BlockHash
		startIdx = 1
	} else {
		state, err = NewStateFromGenesis(genesis)
		if err != nil {
			return nil, nil, nil, err
		}
		prevHash = ZeroHash
		startIdx = 0
	}

	for i := startIdx; i < len(blocks); i++ {
		b := blocks[i]
		expectedHeight := baseHeight + uint64(i)
		if b.Header.Height != expectedHeight {
			return nil, nil, nil, fmt.Errorf("block height gap/mismatch at index %d: got %d, expected %d", i, b.Header.Height, expectedHeight)
		}
		if b.Header.ChainID != genesis.ChainID {
			return nil, nil, nil, fmt.Errorf("block %d chain_id %q does not match genesis %q", b.Header.Height, b.Header.ChainID, genesis.ChainID)
		}
		if b.Header.PrevHash != prevHash {
			return nil, nil, nil, fmt.Errorf("block %d prev_hash mismatch: got %s, expected %s", b.Header.Height, b.Header.PrevHash, prevHash)
		}
		if err := b.VerifyIntegrity(); err != nil {
			return nil, nil, nil, err
		}
		if i == 0 && len(b.Transactions) != 0 {
			return nil, nil, nil, errors.New("genesis block 0 must not contain transactions")
		}
		if i > 0 {
			// Verify BFT commit certificate and expected weighted round-robin proposer against height-1 validators.
			preValidators := state.Validators
			activeCount := len(ActiveValidators(preValidators))
			if b.Commit != nil {
				if err := VerifyCommitCertificate(b.Commit, b, preValidators); err != nil {
					return nil, nil, nil, err
				}
				expectedProposer, err := SelectProposer(preValidators, b.Header.Height, b.Commit.Round)
				if err != nil {
					return nil, nil, nil, fmt.Errorf("select expected proposer for block %d: %w", b.Header.Height, err)
				}
				if b.Header.Proposer != expectedProposer.Address {
					return nil, nil, nil, fmt.Errorf("block %d proposer %s does not match expected weighted round-robin proposer %s (round %d)",
						b.Header.Height, b.Header.Proposer, expectedProposer.Address, b.Commit.Round)
				}
			} else if activeCount > 1 {
				return nil, nil, nil, fmt.Errorf("block %d missing BFT commit certificate for multi-validator set (%d active validators)",
					b.Header.Height, activeCount)
			}
		}
		for txIdx, tx := range b.Transactions {
			if err := state.ApplyTransaction(tx, b.Header.Height, b.Header.Timestamp); err != nil {
				return nil, nil, nil, fmt.Errorf("block %d tx %d (%s) failed execution: %w", b.Header.Height, txIdx, tx.Hash, err)
			}
			txCount++
		}
		computedRoot, err := state.StateRoot()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("compute state root at block %d: %w", b.Header.Height, err)
		}
		if b.Header.StateRoot != computedRoot {
			return nil, nil, nil, fmt.Errorf("block %d state_root mismatch: got %s, expected %s", b.Header.Height, b.Header.StateRoot, computedRoot)
		}
		state.Height = b.Header.Height
		state.LastBlockHash = b.Hash
		prevHash = b.Hash
	}

	tip := blocks[len(blocks)-1]
	report := &VerifyReport{
		Valid:             true,
		ChainID:           genesis.ChainID,
		BlocksVerified:    len(blocks),
		TransactionsTotal: txCount,
		TipHeight:         tip.Header.Height,
		TipHash:           tip.Hash,
		StateRoot:         tip.Header.StateRoot,
	}
	return state, blocks, report, nil
}

// VerifyChain validates the entire on-disk chain and returns its VerifyReport.
func VerifyChain(home string) (*VerifyReport, error) {
	_, _, report, err := ReplayAndVerify(home)
	return report, err
}

func writeJSONAtomic(path string, value any, mode os.FileMode) error {
	clean := filepath.Clean(path)
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	tmpPath := clean + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, clean)
}

// LoadGenesisHash returns the chain's genesis block hash, honoring snapshot_anchor.json for state-synced nodes.
func (st *Store) LoadGenesisHash(blocks []Block) string {
	if anchor, err := LoadSnapshotFile(st.SnapshotAnchorPath()); err == nil && anchor.GenesisHash != "" {
		return anchor.GenesisHash
	}
	if len(blocks) > 0 {
		return blocks[0].Hash
	}
	return ZeroHash
}
