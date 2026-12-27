package chain

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0ai-Cyberviser/0ai-assurance-network/internal/project"
)

// BuildGenesisFromProject constructs a GenesisConfig from the repository's config/ bundle
// (or falls back to defaults when root is empty) and seeds the local proposer as validator & funded account.
func BuildGenesisFromProject(root string, proposer KeyPair, moniker string, chainIDOverride string, initialBalance uint64) (GenesisConfig, error) {
	if initialBalance == 0 {
		initialBalance = DefaultInitialBalance
	}
	chainID := DefaultChainID
	baseDenom := DefaultBaseDenom
	displayDenom := DefaultDisplayDenom
	proposalBond := DefaultProposalBond
	minSelfBond := DefaultMinSelfBond
	minAuditorBond := DefaultMinAuditorBond
	proposerValID := "val-1"
	proposerPower := uint64(20)
	if strings.TrimSpace(moniker) == "" {
		moniker = "validator-1"
	}

	if strings.TrimSpace(root) != "" {
		bundle, err := project.LoadBundle(root)
		if err != nil {
			return GenesisConfig{}, fmt.Errorf("load project config bundle from %s: %w", root, err)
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
		if v, err := ParseCoinAmount(bundle.Genesis.Governance.ProposalBond, baseDenom); err == nil && v > 0 {
			proposalBond = v
		}
		if v, err := ParseCoinAmount(bundle.Genesis.Staking.MinimumSelfBond, baseDenom); err == nil && v > 0 {
			minSelfBond = v
		}
		if v, err := ParseCoinAmount(bundle.Genesis.Attest.MinimumAuditorBond, baseDenom); err == nil && v > 0 {
			minAuditorBond = v
		}
		if len(bundle.Topology.Validators) > 0 {
			first := bundle.Topology.Validators[0]
			if first.ID != "" {
				proposerValID = first.ID
			}
			if first.VotingPower > 0 {
				proposerPower = uint64(first.VotingPower)
			}
			if moniker == "validator-1" && first.Moniker != "" {
				moniker = first.Moniker
			}
		}
	}

	if strings.TrimSpace(chainIDOverride) != "" {
		chainID = strings.TrimSpace(chainIDOverride)
	}

	return GenesisConfig{
		ChainID:        chainID,
		GenesisTime:    time.Now().UTC().Format(time.RFC3339Nano),
		BaseDenom:      baseDenom,
		DisplayDenom:   displayDenom,
		ProposalBond:   proposalBond,
		MinSelfBond:    minSelfBond,
		MinAuditorBond: minAuditorBond,
		Accounts: []GenesisAccount{
			{Address: TreasuryAddress, Balance: 100_000_000_000, Reputation: 0},
			{Address: proposer.Address, Balance: initialBalance, Reputation: 10},
		},
		Validators: []Validator{
			{
				ID:          proposerValID,
				Moniker:     moniker,
				Address:     proposer.Address,
				PubKey:      proposer.PubKeyHex(),
				VotingPower: proposerPower,
				SelfBond:    minSelfBond,
				Active:      true,
			},
		},
	}, nil
}

// NewStateFromGenesis initializes a deterministic ChainState from a validated GenesisConfig.
func NewStateFromGenesis(g GenesisConfig) (*ChainState, error) {
	if strings.TrimSpace(g.ChainID) == "" {
		return nil, errors.New("genesis chain_id is required")
	}
	if strings.TrimSpace(g.BaseDenom) == "" {
		g.BaseDenom = DefaultBaseDenom
	}
	if g.ProposalBond == 0 {
		g.ProposalBond = DefaultProposalBond
	}
	if g.MinSelfBond == 0 {
		g.MinSelfBond = DefaultMinSelfBond
	}
	if g.MinAuditorBond == 0 {
		g.MinAuditorBond = DefaultMinAuditorBond
	}

	st := &ChainState{
		ChainID:            g.ChainID,
		BaseDenom:          g.BaseDenom,
		Height:             0,
		LastBlockHash:      ZeroHash,
		Paused:             false,
		ProposalBond:       g.ProposalBond,
		MinSelfBond:        g.MinSelfBond,
		MinAuditorBond:     g.MinAuditorBond,
		AppealWindowBlocks: DefaultAppealWindowBlocks,
		FeeSplitBps:        DefaultFeeSplitBps(),
		NextProposalID:     1,
		SignerEpoch:        0,
		ActiveSigners:      []string{},
		SignerRotations:    []SignerRotationRecord{},
		TreasurySpends:     []TreasurySpendRecord{},
		Accounts:           make(map[string]*Account, len(g.Accounts)+1),
		Validators:         make(map[string]*Validator, len(g.Validators)),
		Proposals:          make(map[uint64]*Proposal),
		Attestations:       make(map[string]*Attestation),
		Services:           make(map[string]*ServiceRecord),
		Releases:           make(map[string]*ReleaseRecord),
	}

	for _, acc := range g.Accounts {
		if err := ValidateAddress(acc.Address); err != nil {
			return nil, fmt.Errorf("invalid genesis account %q: %w", acc.Address, err)
		}
		if _, exists := st.Accounts[acc.Address]; exists {
			return nil, fmt.Errorf("duplicate genesis account %q", acc.Address)
		}
		st.Accounts[acc.Address] = &Account{
			Address:    acc.Address,
			Balance:    acc.Balance,
			Nonce:      0,
			Reputation: acc.Reputation,
		}
	}
	if _, ok := st.Accounts[TreasuryAddress]; !ok {
		st.Accounts[TreasuryAddress] = &Account{Address: TreasuryAddress}
	}

	for _, val := range g.Validators {
		if strings.TrimSpace(val.ID) == "" {
			return nil, errors.New("genesis validator id is required")
		}
		if err := ValidateAddress(val.Address); err != nil {
			return nil, fmt.Errorf("invalid genesis validator address %q: %w", val.Address, err)
		}
		if _, err := ParsePubKeyHex(val.PubKey); err != nil {
			return nil, fmt.Errorf("invalid genesis validator pubkey for %s: %w", val.ID, err)
		}
		if _, exists := st.Validators[val.ID]; exists {
			return nil, fmt.Errorf("duplicate genesis validator %q", val.ID)
		}
		valCopy := val
		st.Validators[val.ID] = &valCopy
	}

	return st, nil
}

// Clone returns a deep copy of ChainState for atomic block/tx simulation.
func (s *ChainState) Clone() *ChainState {
	cp := &ChainState{
		ChainID:            s.ChainID,
		BaseDenom:          s.BaseDenom,
		Height:             s.Height,
		LastBlockHash:      s.LastBlockHash,
		Paused:             s.Paused,
		ProposalBond:       s.ProposalBond,
		MinSelfBond:        s.MinSelfBond,
		MinAuditorBond:     s.MinAuditorBond,
		AppealWindowBlocks: s.AppealWindowBlocks,
		FeeSplitBps:        make(map[string]uint64, len(s.FeeSplitBps)),
		NextProposalID:     s.NextProposalID,
		SignerEpoch:        s.SignerEpoch,
		ActiveSigners:      append([]string{}, s.ActiveSigners...),
		SignerPolicyDigest: s.SignerPolicyDigest,
		SignerRotations:    make([]SignerRotationRecord, len(s.SignerRotations)),
		TreasurySpends:     append([]TreasurySpendRecord{}, s.TreasurySpends...),
		Accounts:           make(map[string]*Account, len(s.Accounts)),
		Validators:         make(map[string]*Validator, len(s.Validators)),
		Proposals:          make(map[uint64]*Proposal, len(s.Proposals)),
		Attestations:       make(map[string]*Attestation, len(s.Attestations)),
		Services:           make(map[string]*ServiceRecord, len(s.Services)),
		Releases:           make(map[string]*ReleaseRecord, len(s.Releases)),
	}
	for k, v := range s.FeeSplitBps {
		cp.FeeSplitBps[k] = v
	}
	for i, sr := range s.SignerRotations {
		srCopy := sr
		srCopy.Signers = append([]string(nil), sr.Signers...)
		cp.SignerRotations[i] = srCopy
	}
	for k, v := range s.Services {
		sc := *v
		cp.Services[k] = &sc
	}
	for k, v := range s.Releases {
		rc := *v
		cp.Releases[k] = &rc
	}
	for k, v := range s.Accounts {
		ac := *v
		cp.Accounts[k] = &ac
	}
	for k, v := range s.Validators {
		vc := *v
		cp.Validators[k] = &vc
	}
	for k, v := range s.Proposals {
		pc := *v
		pc.Action = cloneAction(v.Action)
		pc.Votes = make(map[string]VoteRecord, len(v.Votes))
		for vk, vv := range v.Votes {
			pc.Votes[vk] = vv
		}
		cp.Proposals[k] = &pc
	}
	for k, v := range s.Attestations {
		ac := *v
		cp.Attestations[k] = &ac
	}
	return cp
}

func (s *ChainState) getOrCreateAccount(addr string) *Account {
	acc, ok := s.Accounts[addr]
	if !ok {
		acc = &Account{Address: addr}
		s.Accounts[addr] = acc
	}
	return acc
}

func safeAddUint64(a, b uint64) (uint64, error) {
	if a > ^uint64(0)-b {
		return 0, errors.New("uint64 overflow")
	}
	return a + b, nil
}

// ApplyTransaction validates and executes a single signed transaction against ChainState.
func (s *ChainState) ApplyTransaction(tx Transaction, blockHeight uint64, blockTime string) error {
	if tx.ChainID != s.ChainID {
		return fmt.Errorf("tx chain_id %q does not match state chain_id %q", tx.ChainID, s.ChainID)
	}
	if err := tx.VerifySignature(); err != nil {
		return err
	}

	sender, ok := s.Accounts[tx.From]
	if !ok {
		return fmt.Errorf("sender account %s does not exist", tx.From)
	}
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("invalid nonce for %s: got %d, expected %d", tx.From, tx.Nonce, sender.Nonce)
	}
	if sender.Balance < tx.Fee {
		return fmt.Errorf("insufficient balance for fee: have %d, need %d", sender.Balance, tx.Fee)
	}
	if s.Paused && !isGovernanceTxType(tx.Type) {
		return errors.New("chain is currently in emergency pause; only governance transactions are allowed")
	}

	switch tx.Type {
	case TxTypeTransfer:
		var p TransferPayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode transfer payload: %w", err)
		}
		if err := ValidateAddress(p.To); err != nil {
			return fmt.Errorf("invalid transfer recipient: %w", err)
		}
		if p.Amount == 0 {
			return errors.New("transfer amount must be > 0")
		}
		totalCost, err := safeAddUint64(tx.Fee, p.Amount)
		if err != nil || sender.Balance < totalCost {
			return fmt.Errorf("insufficient balance for transfer: have %d, need %d", sender.Balance, totalCost)
		}
		recipient := s.getOrCreateAccount(p.To)
		newRecipientBal, err := safeAddUint64(recipient.Balance, p.Amount)
		if err != nil {
			return err
		}
		sender.Balance -= totalCost
		recipient.Balance = newRecipientBal

	case TxTypeValidatorUpdate:
		var p ValidatorUpdatePayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode validator_update payload: %w", err)
		}
		if strings.TrimSpace(p.ValidatorID) == "" {
			return errors.New("validator_id is required")
		}
		if strings.TrimSpace(p.Moniker) == "" {
			return errors.New("validator moniker is required")
		}
		pubKey := strings.TrimSpace(p.PubKey)
		if pubKey == "" {
			pubKey = tx.PubKey
		}
		pub, err := ParsePubKeyHex(pubKey)
		if err != nil {
			return fmt.Errorf("invalid validator pub_key: %w", err)
		}
		if p.Active && p.SelfBond < s.MinSelfBond {
			return fmt.Errorf("active validator self_bond %d is below minimum %d", p.SelfBond, s.MinSelfBond)
		}
		if p.Active && p.VotingPower == 0 {
			return errors.New("active validator voting_power must be > 0")
		}

		existing, exists := s.Validators[p.ValidatorID]
		if exists && existing.Address != tx.From {
			return fmt.Errorf("validator %s is owned by %s, not %s", p.ValidatorID, existing.Address, tx.From)
		}

		var deltaBond uint64
		var refundBond uint64
		if !exists {
			deltaBond = p.SelfBond
		} else if p.SelfBond > existing.SelfBond {
			deltaBond = p.SelfBond - existing.SelfBond
		} else {
			refundBond = existing.SelfBond - p.SelfBond
		}

		totalCost, err := safeAddUint64(tx.Fee, deltaBond)
		if err != nil || sender.Balance < totalCost {
			return fmt.Errorf("insufficient balance for validator bond: have %d, need %d", sender.Balance, totalCost)
		}
		sender.Balance -= totalCost
		if refundBond > 0 {
			newBal, err := safeAddUint64(sender.Balance, refundBond)
			if err != nil {
				return err
			}
			sender.Balance = newBal
		}

		s.Validators[p.ValidatorID] = &Validator{
			ID:          p.ValidatorID,
			Moniker:     strings.TrimSpace(p.Moniker),
			Address:     AddressFromPubKey(pub),
			PubKey:      pubKey,
			VotingPower: p.VotingPower,
			SelfBond:    p.SelfBond,
			Active:      p.Active,
		}

	case TxTypeGovPropose:
		var p GovProposePayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode gov_propose payload: %w", err)
		}
		if strings.TrimSpace(p.Title) == "" {
			return errors.New("proposal title is required")
		}
		if p.Deposit < s.ProposalBond {
			return fmt.Errorf("proposal deposit %d is below minimum proposal_bond %d", p.Deposit, s.ProposalBond)
		}
		if err := ValidateGovernanceAction(p.Action); err != nil {
			return fmt.Errorf("invalid governance action: %w", err)
		}
		house := strings.TrimSpace(p.House)
		if house == "" {
			house = HouseTokenHouse
		}
		if house != HouseTokenHouse && house != HouseSafetyCouncil {
			return fmt.Errorf("invalid governance house %q", house)
		}
		category := strings.TrimSpace(p.Category)
		if category == "" {
			category = "general"
		}
		totalCost, err := safeAddUint64(tx.Fee, p.Deposit)
		if err != nil || sender.Balance < totalCost {
			return fmt.Errorf("insufficient balance for proposal deposit: have %d, need %d", sender.Balance, totalCost)
		}
		sender.Balance -= totalCost

		propID := s.NextProposalID
		s.NextProposalID++
		s.Proposals[propID] = &Proposal{
			ID:            propID,
			Proposer:      tx.From,
			Title:         strings.TrimSpace(p.Title),
			Description:   strings.TrimSpace(p.Description),
			Category:      category,
			House:         house,
			Deposit:       p.Deposit,
			Status:        ProposalStatusVoting,
			CreatedHeight: blockHeight,
			Action:        cloneAction(p.Action),
			Votes:         make(map[string]VoteRecord),
		}

	case TxTypeGovVote:
		var p GovVotePayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode gov_vote payload: %w", err)
		}
		prop, ok := s.Proposals[p.ProposalID]
		if !ok {
			return fmt.Errorf("proposal %d not found", p.ProposalID)
		}
		if prop.Status != ProposalStatusVoting {
			return fmt.Errorf("proposal %d is not open for voting (status: %s)", p.ProposalID, prop.Status)
		}
		switch p.Option {
		case VoteOptionYes, VoteOptionNo, VoteOptionAbstain, VoteOptionVeto:
		default:
			return fmt.Errorf("invalid vote option %q", p.Option)
		}
		house := strings.TrimSpace(p.House)
		if house == "" {
			house = prop.House
		}
		if house != HouseTokenHouse && house != HouseSafetyCouncil {
			return fmt.Errorf("invalid governance house %q", house)
		}
		sender.Balance -= tx.Fee

		weight := s.votingWeight(tx.From)
		prop.Votes[tx.From] = VoteRecord{
			Voter:  tx.From,
			Option: p.Option,
			House:  house,
			Weight: weight,
			Height: blockHeight,
		}

	case TxTypeGovTally:
		var p GovTallyPayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode gov_tally payload: %w", err)
		}
		prop, ok := s.Proposals[p.ProposalID]
		if !ok {
			return fmt.Errorf("proposal %d not found", p.ProposalID)
		}
		if prop.Status != ProposalStatusVoting {
			return fmt.Errorf("proposal %d already tallied (status: %s)", p.ProposalID, prop.Status)
		}
		sender.Balance -= tx.Fee

		var tally TallyResult
		for _, vote := range prop.Votes {
			switch vote.Option {
			case VoteOptionYes:
				tally.Yes += vote.Weight
			case VoteOptionNo:
				tally.No += vote.Weight
			case VoteOptionAbstain:
				tally.Abstain += vote.Weight
			case VoteOptionVeto:
				tally.Veto += vote.Weight
			}
			tally.Total += vote.Weight
		}
		prop.Tally = tally
		prop.TalliedHeight = blockHeight

		if tally.Total > 0 && tally.Veto*3 > tally.Total {
			prop.Status = ProposalStatusVetoed
			treasury := s.getOrCreateAccount(TreasuryAddress)
			treasury.Balance += prop.Deposit
		} else if tally.Yes > tally.No && tally.Yes > 0 {
			prop.Status = ProposalStatusPassed
			proposerAcc := s.getOrCreateAccount(prop.Proposer)
			proposerAcc.Balance += prop.Deposit
		} else {
			prop.Status = ProposalStatusRejected
			proposerAcc := s.getOrCreateAccount(prop.Proposer)
			proposerAcc.Balance += prop.Deposit
		}

	case TxTypeAttestationSubmit:
		var p AttestationSubmitPayload
		if err := json.Unmarshal(tx.Payload, &p); err != nil {
			return fmt.Errorf("decode attestation_submit payload: %w", err)
		}
		attID := strings.TrimSpace(p.AttestationID)
		if attID == "" {
			return errors.New("attestation_id is required")
		}
		if _, exists := s.Attestations[attID]; exists {
			return fmt.Errorf("attestation %q already exists", attID)
		}
		if strings.TrimSpace(p.ServiceID) == "" {
			return errors.New("service_id is required")
		}
		if strings.TrimSpace(p.ReleaseVersion) == "" {
			return errors.New("release_version is required")
		}
		if strings.TrimSpace(p.ArtifactDigest) == "" {
			return errors.New("artifact_digest is required")
		}
		switch p.Verdict {
		case VerdictPass, VerdictFail, VerdictConditional:
		default:
			return fmt.Errorf("invalid attestation verdict %q", p.Verdict)
		}
		if p.Bond < s.MinAuditorBond {
			return fmt.Errorf("attestation bond %d is below minimum %d", p.Bond, s.MinAuditorBond)
		}
		totalCost, err := safeAddUint64(tx.Fee, p.Bond)
		if err != nil || sender.Balance < totalCost {
			return fmt.Errorf("insufficient balance for attestation bond: have %d, need %d", sender.Balance, totalCost)
		}
		sender.Balance -= totalCost
		sender.Reputation++

		s.Attestations[attID] = &Attestation{
			ID:                   attID,
			ServiceID:            strings.TrimSpace(p.ServiceID),
			ReleaseVersion:       strings.TrimSpace(p.ReleaseVersion),
			ArtifactDigest:       strings.TrimSpace(p.ArtifactDigest),
			Auditor:              tx.From,
			Verdict:              p.Verdict,
			Notes:                strings.TrimSpace(p.Notes),
			Bond:                 p.Bond,
			Status:               AttestationStatusPending,
			AppealDeadlineHeight: blockHeight + s.AppealWindowBlocks,
			Height:               blockHeight,
			TxHash:               tx.Hash,
			RecordedAt:           blockTime,
		}

	case TxTypeGovExecute:
		if err := s.applyGovExecute(tx, sender, blockHeight, blockTime); err != nil {
			return err
		}
	case TxTypeRegisterService:
		if err := s.applyRegisterService(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeProposeRelease:
		if err := s.applyProposeRelease(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeActivateRelease:
		if err := s.applyActivateRelease(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeRetireService:
		if err := s.applyRetireService(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeAppealAttestation:
		if err := s.applyAppealAttestation(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeFinalizeAttestation:
		if err := s.applyFinalizeAttestation(tx, sender, blockHeight); err != nil {
			return err
		}
	case TxTypeResolveAppeal:
		if err := s.applyResolveAppeal(tx, sender, blockHeight); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported transaction type %q", tx.Type)
	}

	sender.Nonce++
	if tx.Fee > 0 {
		treasury := s.getOrCreateAccount(TreasuryAddress)
		newTreasuryBal, err := safeAddUint64(treasury.Balance, tx.Fee)
		if err != nil {
			return err
		}
		treasury.Balance = newTreasuryBal
	}
	return nil
}

func (s *ChainState) votingWeight(addr string) uint64 {
	var valPower uint64
	for _, v := range s.Validators {
		if v.Active && v.Address == addr {
			valPower += v.VotingPower
		}
	}
	if valPower > 0 {
		return valPower
	}
	if acc, ok := s.Accounts[addr]; ok && acc.Balance >= 1_000_000 {
		return acc.Balance / 1_000_000
	}
	return 1
}
