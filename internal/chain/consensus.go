package chain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// PrecommitVote is a validator's Ed25519 signature over a proposed block hash at (height, round).
type PrecommitVote struct {
	ChainID   string `json:"chain_id"`
	Height    uint64 `json:"height"`
	Round     uint32 `json:"round"`
	BlockHash string `json:"block_hash"`
	Validator string `json:"validator"`
	PubKey    string `json:"pub_key"`
	Signature string `json:"signature"`
}

// CommitCertificate aggregates >= 2/3+ voting-power Ed25519 precommit votes sealing a finalized block.
type CommitCertificate struct {
	Height    uint64          `json:"height"`
	Round     uint32          `json:"round"`
	BlockHash string          `json:"block_hash"`
	Votes     []PrecommitVote `json:"votes"`
}

// ActiveValidators returns all active validators with VotingPower > 0 in deterministic sorted order.
func ActiveValidators(validators map[string]*Validator) []Validator {
	active := make([]Validator, 0, len(validators))
	for _, v := range validators {
		if v != nil && v.Active && v.VotingPower > 0 {
			active = append(active, *v)
		}
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].ID != active[j].ID {
			return active[i].ID < active[j].ID
		}
		return active[i].Address < active[j].Address
	})
	return active
}

// TotalVotingPower returns the sum of voting power across all active validators.
func TotalVotingPower(validators map[string]*Validator) uint64 {
	var total uint64
	for _, v := range ActiveValidators(validators) {
		total += v.VotingPower
	}
	return total
}

// QuorumVotingPower returns the strict 2/3+1 BFT quorum threshold for total voting power.
func QuorumVotingPower(total uint64) uint64 {
	if total == 0 {
		return 0
	}
	return (2*total)/3 + 1
}

// SelectProposer deterministically selects the block proposer for (height, round) using
// smooth weighted round-robin over the sorted active validator set.
// Because smooth WRR is strictly periodic with period totalWeight, it runs in O(totalWeight * N)
// independent of height and interleaves proposers smoothly in proportion to VotingPower.
func SelectProposer(validators map[string]*Validator, height uint64, round uint32) (Validator, error) {
	active := ActiveValidators(validators)
	if len(active) == 0 {
		return Validator{}, errors.New("no active validators with voting power > 0")
	}
	if len(active) == 1 {
		return active[0], nil
	}

	var totalWeight int64
	for _, v := range active {
		totalWeight += int64(v.VotingPower)
	}
	if totalWeight <= 0 {
		return Validator{}, errors.New("total active voting power must be > 0")
	}

	// Effective step modulo totalWeight (period of smooth WRR).
	step := (height + uint64(round)) % uint64(totalWeight)
	current := make([]int64, len(active))
	var chosen int
	for s := uint64(0); s <= step; s++ {
		bestIdx := 0
		for i, v := range active {
			current[i] += int64(v.VotingPower)
			if i == 0 || current[i] > current[bestIdx] {
				bestIdx = i
			}
		}
		current[bestIdx] -= totalWeight
		chosen = bestIdx
	}
	return active[chosen], nil
}

// PrecommitSignBytes returns the canonical payload signed by a validator for a BFT precommit vote.
func PrecommitSignBytes(chainID string, height uint64, round uint32, blockHash string) []byte {
	return []byte(fmt.Sprintf("precommit|%s|%d|%d|%s", chainID, height, round, blockHash))
}

// SignPrecommit creates and signs a PrecommitVote for (chainID, height, round, blockHash).
func SignPrecommit(chainID string, height uint64, round uint32, blockHash string, kp KeyPair) (PrecommitVote, error) {
	if strings.TrimSpace(chainID) == "" {
		return PrecommitVote{}, errors.New("precommit chain_id is required")
	}
	if strings.TrimSpace(blockHash) == "" {
		return PrecommitVote{}, errors.New("precommit block_hash is required")
	}
	msg := PrecommitSignBytes(chainID, height, round, blockHash)
	sig, err := SignBytes(kp.PrivateKey, msg)
	if err != nil {
		return PrecommitVote{}, err
	}
	return PrecommitVote{
		ChainID:   chainID,
		Height:    height,
		Round:     round,
		BlockHash: blockHash,
		Validator: kp.Address,
		PubKey:    kp.PubKeyHex(),
		Signature: sig,
	}, nil
}

// Verify checks the validator address derivation and Ed25519 signature of a PrecommitVote.
func (v PrecommitVote) Verify() error {
	if err := ValidateAddress(v.Validator); err != nil {
		return fmt.Errorf("invalid vote validator address: %w", err)
	}
	pub, err := ParsePubKeyHex(v.PubKey)
	if err != nil {
		return fmt.Errorf("invalid vote public key: %w", err)
	}
	if AddressFromPubKey(pub) != v.Validator {
		return errors.New("precommit validator address does not match public key")
	}
	msg := PrecommitSignBytes(v.ChainID, v.Height, v.Round, v.BlockHash)
	if err := VerifyBytes(v.PubKey, msg, v.Signature); err != nil {
		return fmt.Errorf("precommit signature verification failed: %w", err)
	}
	return nil
}

// VerifyCommitCertificate cryptographically validates a BFT CommitCertificate against block
// and the active validator set from height-1, ensuring >= 2/3+1 voting power with no duplicate voters.
func VerifyCommitCertificate(cert *CommitCertificate, block Block, validators map[string]*Validator) error {
	if cert == nil {
		return fmt.Errorf("block %d missing BFT commit certificate", block.Header.Height)
	}
	if cert.Height != block.Header.Height {
		return fmt.Errorf("commit cert height %d does not match block height %d", cert.Height, block.Header.Height)
	}
	if cert.BlockHash != block.Hash {
		return fmt.Errorf("commit cert block_hash %s does not match block hash %s", cert.BlockHash, block.Hash)
	}
	if len(cert.Votes) == 0 {
		return fmt.Errorf("block %d commit certificate contains no votes", block.Header.Height)
	}

	active := ActiveValidators(validators)
	if len(active) == 0 {
		return errors.New("cannot verify commit certificate with empty active validator set")
	}
	byAddr := make(map[string]Validator, len(active))
	var totalPower uint64
	for _, v := range active {
		byAddr[v.Address] = v
		totalPower += v.VotingPower
	}
	quorum := QuorumVotingPower(totalPower)

	seen := make(map[string]struct{}, len(cert.Votes))
	var votedPower uint64
	for idx, vote := range cert.Votes {
		if vote.ChainID != block.Header.ChainID {
			return fmt.Errorf("vote %d chain_id %q does not match block chain_id %q", idx, vote.ChainID, block.Header.ChainID)
		}
		if vote.Height != cert.Height {
			return fmt.Errorf("vote %d height %d does not match commit height %d", idx, vote.Height, cert.Height)
		}
		if vote.Round != cert.Round {
			return fmt.Errorf("vote %d round %d does not match commit round %d", idx, vote.Round, cert.Round)
		}
		if vote.BlockHash != cert.BlockHash {
			return fmt.Errorf("vote %d block_hash %s does not match commit block_hash %s", idx, vote.BlockHash, cert.BlockHash)
		}
		if err := vote.Verify(); err != nil {
			return fmt.Errorf("vote %d invalid: %w", idx, err)
		}
		if _, dup := seen[vote.Validator]; dup {
			return fmt.Errorf("duplicate precommit vote from validator %s", vote.Validator)
		}
		val, ok := byAddr[vote.Validator]
		if !ok {
			return fmt.Errorf("precommit voter %s is not an active validator", vote.Validator)
		}
		if !strings.EqualFold(val.PubKey, vote.PubKey) {
			return fmt.Errorf("precommit voter %s public key does not match active validator set", vote.Validator)
		}
		seen[vote.Validator] = struct{}{}
		votedPower += val.VotingPower
	}

	if votedPower < quorum {
		return fmt.Errorf("insufficient BFT quorum at height %d: voted_power=%d < quorum=%d (total=%d)",
			block.Header.Height, votedPower, quorum, totalPower)
	}
	return nil
}
