package chain

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	snapshotsDirName       = "snapshots"
	snapshotAnchorFileName = "snapshot_anchor.json"
)

// StateSnapshot is an Ed25519-signed, cryptographically verifiable point-in-time state snapshot
// enabling fast state-sync bootstrap for new validators.
type StateSnapshot struct {
	ChainID       string      `json:"chain_id"`
	GenesisHash   string      `json:"genesis_hash"`
	Height        uint64      `json:"height"`
	BlockHash     string      `json:"block_hash"`
	StateRoot     string      `json:"state_root"`
	Timestamp     string      `json:"timestamp"`
	State         *ChainState `json:"state"`
	LatestBlock   Block       `json:"latest_block"`
	SnapshotHash  string      `json:"snapshot_hash"`
	SignerAddress string      `json:"signer_address"`
	SignerPubKey  string      `json:"signer_pub_key"`
	Signature     string      `json:"signature"`
}

// SnapshotMeta summarizes a persisted StateSnapshot without embedding the full state payload.
type SnapshotMeta struct {
	Height        uint64 `json:"height"`
	BlockHash     string `json:"block_hash"`
	StateRoot     string `json:"state_root"`
	SnapshotHash  string `json:"snapshot_hash"`
	SignerAddress string `json:"signer_address"`
	Timestamp     string `json:"timestamp"`
	FilePath      string `json:"file_path,omitempty"`
}

type snapshotHashDoc struct {
	ChainID     string      `json:"chain_id"`
	GenesisHash string      `json:"genesis_hash"`
	Height      uint64      `json:"height"`
	BlockHash   string      `json:"block_hash"`
	StateRoot   string      `json:"state_root"`
	Timestamp   string      `json:"timestamp"`
	State       *ChainState `json:"state"`
	LatestBlock Block       `json:"latest_block"`
}

// ComputeSnapshotHash returns the deterministic SHA-256 hash over the snapshot's canonical payload.
func (s StateSnapshot) ComputeSnapshotHash() (string, error) {
	raw, err := CanonicalJSON(snapshotHashDoc{
		ChainID:     s.ChainID,
		GenesisHash: s.GenesisHash,
		Height:      s.Height,
		BlockHash:   s.BlockHash,
		StateRoot:   s.StateRoot,
		Timestamp:   s.Timestamp,
		State:       s.State,
		LatestBlock: s.LatestBlock,
	})
	if err != nil {
		return "", err
	}
	return SHA256Hex(raw), nil
}

// SnapshotSignBytes returns the canonical payload signed by the validator creating a snapshot.
func SnapshotSignBytes(chainID string, height uint64, blockHash, stateRoot, snapshotHash string) []byte {
	return []byte(fmt.Sprintf("snapshot|%s|%d|%s|%s|%s", chainID, height, blockHash, stateRoot, snapshotHash))
}

// CreateSnapshot constructs and Ed25519-signs a verifiable StateSnapshot for (state, latestBlock).
func CreateSnapshot(state *ChainState, latestBlock Block, genesisHash string, signer KeyPair) (StateSnapshot, error) {
	if state == nil {
		return StateSnapshot{}, errors.New("state is required to create snapshot")
	}
	cloned := state.Clone()
	root, err := cloned.StateRoot()
	if err != nil {
		return StateSnapshot{}, err
	}
	if latestBlock.Header.StateRoot != root {
		return StateSnapshot{}, fmt.Errorf("latest block state_root %s does not match state root %s", latestBlock.Header.StateRoot, root)
	}
	snap := StateSnapshot{
		ChainID:       cloned.ChainID,
		GenesisHash:   genesisHash,
		Height:        latestBlock.Header.Height,
		BlockHash:     latestBlock.Hash,
		StateRoot:     root,
		Timestamp:     time.Now().UTC().Format(time.RFC3339Nano),
		State:         cloned,
		LatestBlock:   latestBlock,
		SignerAddress: signer.Address,
		SignerPubKey:  signer.PubKeyHex(),
	}
	hash, err := snap.ComputeSnapshotHash()
	if err != nil {
		return StateSnapshot{}, err
	}
	snap.SnapshotHash = hash
	sig, err := SignBytes(signer.PrivateKey, SnapshotSignBytes(snap.ChainID, snap.Height, snap.BlockHash, snap.StateRoot, snap.SnapshotHash))
	if err != nil {
		return StateSnapshot{}, err
	}
	snap.Signature = sig
	return snap, nil
}

// VerifySnapshot cryptographically verifies a StateSnapshot's state root, block integrity,
// snapshot hash, Ed25519 signature, and active-validator signer authorization.
func VerifySnapshot(snap StateSnapshot, expectedChainID, expectedGenesisHash string) error {
	if snap.State == nil {
		return errors.New("snapshot missing state payload")
	}
	if strings.TrimSpace(snap.ChainID) == "" {
		return errors.New("snapshot chain_id is required")
	}
	if expectedChainID != "" && snap.ChainID != expectedChainID {
		return fmt.Errorf("snapshot chain_id %q does not match expected %q", snap.ChainID, expectedChainID)
	}
	if expectedGenesisHash != "" && snap.GenesisHash != expectedGenesisHash {
		return fmt.Errorf("snapshot genesis_hash %q does not match expected %q", snap.GenesisHash, expectedGenesisHash)
	}
	if snap.State.ChainID != snap.ChainID {
		return fmt.Errorf("snapshot embedded state chain_id %q does not match %q", snap.State.ChainID, snap.ChainID)
	}
	if snap.Height != snap.LatestBlock.Header.Height {
		return fmt.Errorf("snapshot height %d does not match latest_block height %d", snap.Height, snap.LatestBlock.Header.Height)
	}
	if snap.BlockHash != snap.LatestBlock.Hash {
		return fmt.Errorf("snapshot block_hash %s does not match latest_block hash %s", snap.BlockHash, snap.LatestBlock.Hash)
	}
	if err := snap.LatestBlock.VerifyIntegrity(); err != nil {
		return fmt.Errorf("snapshot latest_block integrity failed: %w", err)
	}

	recomputedRoot, err := snap.State.StateRoot()
	if err != nil {
		return fmt.Errorf("recompute snapshot state root: %w", err)
	}
	if snap.StateRoot != recomputedRoot {
		return fmt.Errorf("snapshot state_root mismatch: got %s, expected %s", snap.StateRoot, recomputedRoot)
	}
	if snap.LatestBlock.Header.StateRoot != recomputedRoot {
		return fmt.Errorf("snapshot latest_block state_root mismatch: got %s, expected %s", snap.LatestBlock.Header.StateRoot, recomputedRoot)
	}

	recomputedHash, err := snap.ComputeSnapshotHash()
	if err != nil {
		return fmt.Errorf("recompute snapshot hash: %w", err)
	}
	if snap.SnapshotHash != recomputedHash {
		return fmt.Errorf("snapshot_hash mismatch: got %s, expected %s", snap.SnapshotHash, recomputedHash)
	}

	if err := ValidateAddress(snap.SignerAddress); err != nil {
		return fmt.Errorf("invalid snapshot signer address: %w", err)
	}
	pub, err := ParsePubKeyHex(snap.SignerPubKey)
	if err != nil {
		return fmt.Errorf("invalid snapshot signer public key: %w", err)
	}
	if AddressFromPubKey(pub) != snap.SignerAddress {
		return errors.New("snapshot signer address does not match public key")
	}
	msg := SnapshotSignBytes(snap.ChainID, snap.Height, snap.BlockHash, snap.StateRoot, snap.SnapshotHash)
	if err := VerifyBytes(snap.SignerPubKey, msg, snap.Signature); err != nil {
		return fmt.Errorf("snapshot signature verification failed: %w", err)
	}

	// If active validators exist, confirm signer is an active validator with matching pubkey.
	activeVals := ActiveValidators(snap.State.Validators)
	if len(activeVals) > 0 {
		matched := false
		for _, v := range activeVals {
			if v.Address == snap.SignerAddress && strings.EqualFold(v.PubKey, snap.SignerPubKey) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("snapshot signer %s is not an active validator in snapshot state", snap.SignerAddress)
		}
	}
	return nil
}

func (st *Store) SnapshotsDir() string       { return filepath.Join(st.Home, snapshotsDirName) }
func (st *Store) SnapshotAnchorPath() string { return filepath.Join(st.Home, snapshotAnchorFileName) }
func (st *Store) SnapshotPath(height uint64) string {
	return filepath.Join(st.SnapshotsDir(), fmt.Sprintf("snapshot-%d.json", height))
}

// SaveSnapshot atomically persists a verified StateSnapshot under <home>/snapshots/snapshot-<height>.json.
func (st *Store) SaveSnapshot(snap StateSnapshot) (string, error) {
	if err := os.MkdirAll(st.SnapshotsDir(), 0o755); err != nil {
		return "", fmt.Errorf("create snapshots dir: %w", err)
	}
	path := st.SnapshotPath(snap.Height)
	if err := writeJSONAtomic(path, snap, 0o644); err != nil {
		return "", fmt.Errorf("write snapshot: %w", err)
	}
	return path, nil
}

// LoadSnapshotFile reads a StateSnapshot from an arbitrary JSON file path.
func LoadSnapshotFile(path string) (StateSnapshot, error) {
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return StateSnapshot{}, fmt.Errorf("read snapshot %s: %w", path, err)
	}
	var snap StateSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return StateSnapshot{}, fmt.Errorf("parse snapshot %s: %w", path, err)
	}
	return snap, nil
}

// LoadSnapshot reads the persisted snapshot at height (or the latest snapshot when height == 0 and no height-0 file exists).
func (st *Store) LoadSnapshot(height uint64) (StateSnapshot, error) {
	return LoadSnapshotFile(st.SnapshotPath(height))
}

// ListSnapshots returns metadata for all persisted snapshots under <home>/snapshots, sorted by height ascending.
func (st *Store) ListSnapshots() ([]SnapshotMeta, error) {
	entries, err := os.ReadDir(st.SnapshotsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SnapshotMeta{}, nil
		}
		return nil, err
	}
	metas := make([]SnapshotMeta, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "snapshot-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(st.SnapshotsDir(), e.Name())
		snap, err := LoadSnapshotFile(fullPath)
		if err != nil {
			continue
		}
		metas = append(metas, SnapshotMeta{
			Height:        snap.Height,
			BlockHash:     snap.BlockHash,
			StateRoot:     snap.StateRoot,
			SnapshotHash:  snap.SnapshotHash,
			SignerAddress: snap.SignerAddress,
			Timestamp:     snap.Timestamp,
			FilePath:      fullPath,
		})
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].Height < metas[j].Height })
	return metas, nil
}

// RestoreSnapshot bootstraps a brand-new node data directory from a cryptographically verified StateSnapshot
// and GenesisConfig so the node can start at snap.Height and sync subsequent blocks from peers immediately.
func RestoreSnapshot(home string, genesis GenesisConfig, snap StateSnapshot, nodeKey KeyPair) (*Store, error) {
	if err := VerifySnapshot(snap, genesis.ChainID, ""); err != nil {
		return nil, fmt.Errorf("cannot restore invalid snapshot: %w", err)
	}
	st := NewStore(home)
	if _, err := os.Stat(st.GenesisPath()); err == nil {
		return nil, fmt.Errorf("chain home %s is already initialized", st.Home)
	}
	if err := os.MkdirAll(st.Home, 0o755); err != nil {
		return nil, fmt.Errorf("create chain home: %w", err)
	}
	if err := SaveKeyFile(st.NodeKeyPath(), nodeKey); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(st.GenesisPath(), genesis, 0o644); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(st.SnapshotAnchorPath(), snap, 0o644); err != nil {
		return nil, err
	}
	restoredState := snap.State.Clone()
	restoredState.Height = snap.Height
	restoredState.LastBlockHash = snap.BlockHash
	if err := st.AppendBlock(snap.LatestBlock, restoredState); err != nil {
		return nil, err
	}
	return st, nil
}

// CreateAndSaveSnapshot creates, signs, and persists a snapshot of the node's current tip state.
func (n *Node) CreateAndSaveSnapshot() (StateSnapshot, string, error) {
	n.mu.RLock()
	stateCopy := n.state.Clone()
	latestBlock := n.blocks[len(n.blocks)-1]
	genHash := n.genesisHash
	signer := n.proposer
	store := n.store
	n.mu.RUnlock()

	snap, err := CreateSnapshot(stateCopy, latestBlock, genHash, signer)
	if err != nil {
		return StateSnapshot{}, "", err
	}
	path, err := store.SaveSnapshot(snap)
	if err != nil {
		return StateSnapshot{}, "", err
	}
	return snap, path, nil
}

// parseHeightParam helper for snapshot endpoints.
func parseOptionalUint64(raw string) (uint64, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}
