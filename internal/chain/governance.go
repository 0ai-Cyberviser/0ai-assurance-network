package chain

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Governance transaction & executable action types.
const (
	TxTypeGovExecute = "gov_execute"

	GovActionParamUpdate      = "param_update"
	GovActionTreasurySpend    = "treasury_spend"
	GovActionEmergencyPause   = "emergency_pause"
	GovActionEmergencyUnpause = "emergency_unpause"
	GovActionSignerRotation   = "signer_rotation"

	DefaultAppealWindowBlocks = uint64(2)
)

// GovernanceAction describes an executable on-chain state change attached to a governance proposal.
type GovernanceAction struct {
	Type string `json:"type"`

	// param_update fields
	ProposalBond       *uint64           `json:"proposal_bond,omitempty"`
	MinSelfBond        *uint64           `json:"min_self_bond,omitempty"`
	MinAuditorBond     *uint64           `json:"min_auditor_bond,omitempty"`
	AppealWindowBlocks *uint64           `json:"appeal_window_blocks,omitempty"`
	FeeSplitBps        map[string]uint64 `json:"fee_split_bps,omitempty"`

	// treasury_spend fields
	Recipient string `json:"recipient,omitempty"`
	Amount    uint64 `json:"amount,omitempty"`
	Reason    string `json:"reason,omitempty"`

	// signer_rotation fields
	Signers      []string `json:"signers,omitempty"`
	PolicyDigest string   `json:"policy_digest,omitempty"`
	ReceiptID    string   `json:"receipt_id,omitempty"`
}

// GovExecutePayload triggers on-chain execution of a passed governance proposal.
type GovExecutePayload struct {
	ProposalID uint64 `json:"proposal_id"`
}

// SignerRotationRecord audits an on-chain checkpoint signer set activation.
type SignerRotationRecord struct {
	Epoch           uint64   `json:"epoch"`
	ProposalID      uint64   `json:"proposal_id"`
	Signers         []string `json:"signers"`
	PolicyDigest    string   `json:"policy_digest"`
	ReceiptID       string   `json:"receipt_id,omitempty"`
	ActivatedHeight uint64   `json:"activated_height"`
	ActivatedAt     string   `json:"activated_at"`
}

// TreasurySpendRecord audits an on-chain governance treasury disbursement.
type TreasurySpendRecord struct {
	ProposalID uint64 `json:"proposal_id"`
	Recipient  string `json:"recipient"`
	Amount     uint64 `json:"amount"`
	Reason     string `json:"reason,omitempty"`
	Height     uint64 `json:"height"`
	ExecutedAt string `json:"executed_at"`
}

// DefaultFeeSplitBps returns the canonical 40/30/20/10 fee split (10,000 bps) from base-genesis.json.
func DefaultFeeSplitBps() map[string]uint64 {
	return map[string]uint64{
		"treasury":         4000,
		"validators":       3000,
		"safety_grants":    2000,
		"incident_reserve": 1000,
	}
}

// ValidateGovernanceAction checks structural validity of an executable governance action at proposal time.
func ValidateGovernanceAction(a *GovernanceAction) error {
	if a == nil {
		return nil
	}
	switch a.Type {
	case GovActionParamUpdate:
		hasAny := a.ProposalBond != nil || a.MinSelfBond != nil || a.MinAuditorBond != nil ||
			a.AppealWindowBlocks != nil || len(a.FeeSplitBps) > 0
		if !hasAny {
			return errors.New("param_update action requires at least one parameter field")
		}
		if a.ProposalBond != nil && *a.ProposalBond == 0 {
			return errors.New("param_update proposal_bond must be > 0")
		}
		if a.MinSelfBond != nil && *a.MinSelfBond == 0 {
			return errors.New("param_update min_self_bond must be > 0")
		}
		if a.MinAuditorBond != nil && *a.MinAuditorBond == 0 {
			return errors.New("param_update min_auditor_bond must be > 0")
		}
		if a.AppealWindowBlocks != nil && *a.AppealWindowBlocks == 0 {
			return errors.New("param_update appeal_window_blocks must be > 0")
		}
		if len(a.FeeSplitBps) > 0 {
			var sum uint64
			for k, v := range a.FeeSplitBps {
				if strings.TrimSpace(k) == "" {
					return errors.New("fee_split_bps key must not be empty")
				}
				if v == 0 {
					return fmt.Errorf("fee_split_bps[%q] must be > 0", k)
				}
				sum += v
			}
			if sum != 10000 {
				return fmt.Errorf("fee_split_bps must sum to 10000, got %d", sum)
			}
		}
		return nil

	case GovActionTreasurySpend:
		if err := ValidateAddress(a.Recipient); err != nil {
			return fmt.Errorf("treasury_spend invalid recipient: %w", err)
		}
		if a.Amount == 0 {
			return errors.New("treasury_spend amount must be > 0")
		}
		return nil

	case GovActionEmergencyPause, GovActionEmergencyUnpause:
		return nil

	case GovActionSignerRotation:
		if len(a.Signers) == 0 {
			return errors.New("signer_rotation requires at least one signer")
		}
		seen := make(map[string]struct{}, len(a.Signers))
		for _, s := range a.Signers {
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				return errors.New("signer_rotation signer id must not be empty")
			}
			if _, dup := seen[trimmed]; dup {
				return fmt.Errorf("signer_rotation duplicate signer %q", trimmed)
			}
			seen[trimmed] = struct{}{}
		}
		if strings.TrimSpace(a.PolicyDigest) == "" {
			return errors.New("signer_rotation policy_digest is required")
		}
		return nil

	default:
		return fmt.Errorf("unsupported governance action type %q", a.Type)
	}
}

// cloneAction returns a deep copy of a GovernanceAction.
func cloneAction(a *GovernanceAction) *GovernanceAction {
	if a == nil {
		return nil
	}
	cp := *a
	if a.ProposalBond != nil {
		v := *a.ProposalBond
		cp.ProposalBond = &v
	}
	if a.MinSelfBond != nil {
		v := *a.MinSelfBond
		cp.MinSelfBond = &v
	}
	if a.MinAuditorBond != nil {
		v := *a.MinAuditorBond
		cp.MinAuditorBond = &v
	}
	if a.AppealWindowBlocks != nil {
		v := *a.AppealWindowBlocks
		cp.AppealWindowBlocks = &v
	}
	if a.FeeSplitBps != nil {
		cp.FeeSplitBps = make(map[string]uint64, len(a.FeeSplitBps))
		for k, v := range a.FeeSplitBps {
			cp.FeeSplitBps[k] = v
		}
	}
	if a.Signers != nil {
		cp.Signers = append([]string(nil), a.Signers...)
	}
	return &cp
}

func isGovernanceTxType(txType string) bool {
	switch txType {
	case TxTypeGovPropose, TxTypeGovVote, TxTypeGovTally, TxTypeGovExecute:
		return true
	default:
		return false
	}
}

// applyGovExecute executes a passed governance proposal's on-chain action deterministically.
func (s *ChainState) applyGovExecute(tx Transaction, sender *Account, blockHeight uint64, blockTime string) error {
	var p GovExecutePayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode gov_execute payload: %w", err)
	}
	prop, ok := s.Proposals[p.ProposalID]
	if !ok {
		return fmt.Errorf("proposal %d not found", p.ProposalID)
	}
	if prop.Status != ProposalStatusPassed {
		return fmt.Errorf("proposal %d cannot be executed (status: %s)", p.ProposalID, prop.Status)
	}
	if prop.Executed {
		return fmt.Errorf("proposal %d has already been executed at height %d", p.ProposalID, prop.ExecutedHeight)
	}
	if prop.Action == nil {
		return fmt.Errorf("proposal %d has no executable governance action", p.ProposalID)
	}
	if err := ValidateGovernanceAction(prop.Action); err != nil {
		return err
	}

	act := prop.Action
	var note string
	switch act.Type {
	case GovActionParamUpdate:
		var updated []string
		if act.ProposalBond != nil {
			s.ProposalBond = *act.ProposalBond
			updated = append(updated, fmt.Sprintf("proposal_bond=%d", *act.ProposalBond))
		}
		if act.MinSelfBond != nil {
			s.MinSelfBond = *act.MinSelfBond
			updated = append(updated, fmt.Sprintf("min_self_bond=%d", *act.MinSelfBond))
		}
		if act.MinAuditorBond != nil {
			s.MinAuditorBond = *act.MinAuditorBond
			updated = append(updated, fmt.Sprintf("min_auditor_bond=%d", *act.MinAuditorBond))
		}
		if act.AppealWindowBlocks != nil {
			s.AppealWindowBlocks = *act.AppealWindowBlocks
			updated = append(updated, fmt.Sprintf("appeal_window_blocks=%d", *act.AppealWindowBlocks))
		}
		if len(act.FeeSplitBps) > 0 {
			s.FeeSplitBps = make(map[string]uint64, len(act.FeeSplitBps))
			for k, v := range act.FeeSplitBps {
				s.FeeSplitBps[k] = v
			}
			updated = append(updated, "fee_split_bps")
		}
		note = "updated params: " + strings.Join(updated, ", ")

	case GovActionTreasurySpend:
		treasury := s.getOrCreateAccount(TreasuryAddress)
		if treasury.Balance < act.Amount {
			return fmt.Errorf("insufficient treasury balance: have %d, need %d", treasury.Balance, act.Amount)
		}
		recipient := s.getOrCreateAccount(act.Recipient)
		newBal, err := safeAddUint64(recipient.Balance, act.Amount)
		if err != nil {
			return err
		}
		treasury.Balance -= act.Amount
		recipient.Balance = newBal
		s.TreasurySpends = append(s.TreasurySpends, TreasurySpendRecord{
			ProposalID: prop.ID,
			Recipient:  act.Recipient,
			Amount:     act.Amount,
			Reason:     strings.TrimSpace(act.Reason),
			Height:     blockHeight,
			ExecutedAt: blockTime,
		})
		note = fmt.Sprintf("disbursed %d %s from treasury to %s", act.Amount, s.BaseDenom, act.Recipient)

	case GovActionEmergencyPause:
		s.Paused = true
		note = "emergency pause activated"

	case GovActionEmergencyUnpause:
		s.Paused = false
		note = "emergency pause lifted"

	case GovActionSignerRotation:
		signers := make([]string, len(act.Signers))
		for i, id := range act.Signers {
			signers[i] = strings.TrimSpace(id)
		}
		sort.Strings(signers)
		s.SignerEpoch++
		s.ActiveSigners = signers
		s.SignerPolicyDigest = strings.TrimSpace(act.PolicyDigest)
		s.SignerRotations = append(s.SignerRotations, SignerRotationRecord{
			Epoch:           s.SignerEpoch,
			ProposalID:      prop.ID,
			Signers:         append([]string(nil), signers...),
			PolicyDigest:    s.SignerPolicyDigest,
			ReceiptID:       strings.TrimSpace(act.ReceiptID),
			ActivatedHeight: blockHeight,
			ActivatedAt:     blockTime,
		})
		note = fmt.Sprintf("activated signer epoch %d (%d signers)", s.SignerEpoch, len(signers))
	}

	sender.Balance -= tx.Fee
	prop.Executed = true
	prop.ExecutedHeight = blockHeight
	prop.ExecutionNote = note
	return nil
}
