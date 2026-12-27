package chain

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Registry & attestation appeal transaction types.
const (
	TxTypeRegisterService     = "register_service"
	TxTypeProposeRelease      = "propose_release"
	TxTypeActivateRelease     = "activate_release"
	TxTypeRetireService       = "retire_service"
	TxTypeAppealAttestation   = "appeal_attestation"
	TxTypeFinalizeAttestation = "finalize_attestation"
	TxTypeResolveAppeal       = "resolve_appeal"

	ServiceStatusActive  = "active"
	ServiceStatusRetired = "retired"

	ReleaseStatusPendingAssurance = "pending_assurance"
	ReleaseStatusActive           = "active"

	AttestationStatusPending   = "pending"
	AttestationStatusAppealed  = "appealed"
	AttestationStatusFinalized = "finalized"
	AttestationStatusRevoked   = "revoked"
)

// ServiceRecord tracks a governed AI service in the on-chain registry module.
type ServiceRecord struct {
	ServiceID      string `json:"service_id"`
	Name           string `json:"name"`
	Owner          string `json:"owner"`
	RepoURL        string `json:"repo_url,omitempty"`
	MetadataDigest string `json:"metadata_digest,omitempty"`
	Status         string `json:"status"`
	RetireReason   string `json:"retire_reason,omitempty"`
	CreatedHeight  uint64 `json:"created_height"`
	RetiredHeight  uint64 `json:"retired_height,omitempty"`
}

// ReleaseRecord tracks a governed release proposal and its assurance-gated activation state.
type ReleaseRecord struct {
	Key             string `json:"key"`
	ServiceID       string `json:"service_id"`
	Version         string `json:"version"`
	ArtifactDigest  string `json:"artifact_digest"`
	Proposer        string `json:"proposer"`
	Status          string `json:"status"`
	AttestationID   string `json:"attestation_id,omitempty"`
	ProposedHeight  uint64 `json:"proposed_height"`
	ActivatedHeight uint64 `json:"activated_height,omitempty"`
}

// ReleaseKey returns the canonical map key for a (serviceID, version) release.
func ReleaseKey(serviceID, version string) string {
	return strings.TrimSpace(serviceID) + "@" + strings.TrimSpace(version)
}

// RegisterServicePayload registers a new governed AI service.
type RegisterServicePayload struct {
	ServiceID      string `json:"service_id"`
	Name           string `json:"name"`
	RepoURL        string `json:"repo_url,omitempty"`
	MetadataDigest string `json:"metadata_digest,omitempty"`
}

// ProposeReleasePayload proposes a new release for an active registered service.
type ProposeReleasePayload struct {
	ServiceID      string `json:"service_id"`
	Version        string `json:"version"`
	ArtifactDigest string `json:"artifact_digest"`
}

// ActivateReleasePayload activates a pending release once a finalized passing attestation exists.
type ActivateReleasePayload struct {
	ServiceID string `json:"service_id"`
	Version   string `json:"version"`
}

// RetireServicePayload retires a registered service so no further releases can be proposed or activated.
type RetireServicePayload struct {
	ServiceID string `json:"service_id"`
	Reason    string `json:"reason,omitempty"`
}

// AppealAttestationPayload opens an appeal against a pending attestation before its appeal deadline.
type AppealAttestationPayload struct {
	AttestationID string `json:"attestation_id"`
	Reason        string `json:"reason"`
	Bond          uint64 `json:"bond"`
}

// FinalizeAttestationPayload finalizes an unappealed attestation once height >= appeal_deadline_height.
type FinalizeAttestationPayload struct {
	AttestationID string `json:"attestation_id"`
}

// ResolveAppealPayload allows an active validator reviewer to uphold (revoke) or reject (finalize) an appeal.
type ResolveAppealPayload struct {
	AttestationID   string `json:"attestation_id"`
	Uphold          bool   `json:"uphold"`
	ResolutionNotes string `json:"resolution_notes,omitempty"`
}

func (s *ChainState) applyRegisterService(tx Transaction, sender *Account, blockHeight uint64) error {
	var p RegisterServicePayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode register_service payload: %w", err)
	}
	svcID := strings.TrimSpace(p.ServiceID)
	if svcID == "" {
		return errors.New("service_id is required")
	}
	if _, exists := s.Services[svcID]; exists {
		return fmt.Errorf("service %q is already registered", svcID)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return errors.New("service name is required")
	}
	sender.Balance -= tx.Fee
	s.Services[svcID] = &ServiceRecord{
		ServiceID:      svcID,
		Name:           name,
		Owner:          tx.From,
		RepoURL:        strings.TrimSpace(p.RepoURL),
		MetadataDigest: strings.TrimSpace(p.MetadataDigest),
		Status:         ServiceStatusActive,
		CreatedHeight:  blockHeight,
	}
	return nil
}

func (s *ChainState) applyProposeRelease(tx Transaction, sender *Account, blockHeight uint64) error {
	var p ProposeReleasePayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode propose_release payload: %w", err)
	}
	svcID := strings.TrimSpace(p.ServiceID)
	version := strings.TrimSpace(p.Version)
	digest := strings.TrimSpace(p.ArtifactDigest)
	if svcID == "" || version == "" || digest == "" {
		return errors.New("service_id, version, and artifact_digest are required")
	}
	svc, ok := s.Services[svcID]
	if !ok {
		return fmt.Errorf("service %q is not registered", svcID)
	}
	if svc.Status != ServiceStatusActive {
		return fmt.Errorf("service %q is %s and cannot accept new releases", svcID, svc.Status)
	}
	if svc.Owner != tx.From {
		return fmt.Errorf("only service owner %s may propose releases for %q", svc.Owner, svcID)
	}
	key := ReleaseKey(svcID, version)
	if _, exists := s.Releases[key]; exists {
		return fmt.Errorf("release %q already exists", key)
	}
	sender.Balance -= tx.Fee
	s.Releases[key] = &ReleaseRecord{
		Key:            key,
		ServiceID:      svcID,
		Version:        version,
		ArtifactDigest: digest,
		Proposer:       tx.From,
		Status:         ReleaseStatusPendingAssurance,
		ProposedHeight: blockHeight,
	}
	return nil
}

func (s *ChainState) applyActivateRelease(tx Transaction, sender *Account, blockHeight uint64) error {
	var p ActivateReleasePayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode activate_release payload: %w", err)
	}
	svcID := strings.TrimSpace(p.ServiceID)
	version := strings.TrimSpace(p.Version)
	svc, ok := s.Services[svcID]
	if !ok {
		return fmt.Errorf("service %q is not registered", svcID)
	}
	if svc.Status != ServiceStatusActive {
		return fmt.Errorf("service %q is %s; cannot activate release", svcID, svc.Status)
	}
	key := ReleaseKey(svcID, version)
	rel, ok := s.Releases[key]
	if !ok {
		return fmt.Errorf("release %q not found", key)
	}
	if rel.Status == ReleaseStatusActive {
		return fmt.Errorf("release %q is already active", key)
	}

	// Enforce validator release-gating rule: requires a finalized passing attestation matching (service_id, version, artifact_digest).
	var matchedID string
	for _, att := range s.Attestations {
		if att.ServiceID == rel.ServiceID &&
			att.ReleaseVersion == rel.Version &&
			att.ArtifactDigest == rel.ArtifactDigest &&
			att.Verdict == VerdictPass &&
			att.Status == AttestationStatusFinalized {
			if matchedID == "" || att.ID < matchedID {
				matchedID = att.ID
			}
		}
	}
	if matchedID == "" {
		return fmt.Errorf("release %q cannot be activated: no finalized passing attestation found for digest %s", key, rel.ArtifactDigest)
	}

	sender.Balance -= tx.Fee
	rel.Status = ReleaseStatusActive
	rel.AttestationID = matchedID
	rel.ActivatedHeight = blockHeight
	return nil
}

func (s *ChainState) applyRetireService(tx Transaction, sender *Account, blockHeight uint64) error {
	var p RetireServicePayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode retire_service payload: %w", err)
	}
	svcID := strings.TrimSpace(p.ServiceID)
	svc, ok := s.Services[svcID]
	if !ok {
		return fmt.Errorf("service %q not found", svcID)
	}
	if svc.Status == ServiceStatusRetired {
		return fmt.Errorf("service %q is already retired", svcID)
	}
	if svc.Owner != tx.From && !s.isActiveValidatorAddress(tx.From) {
		return fmt.Errorf("only service owner %s or an active validator may retire service %q", svc.Owner, svcID)
	}
	sender.Balance -= tx.Fee
	svc.Status = ServiceStatusRetired
	svc.RetireReason = strings.TrimSpace(p.Reason)
	svc.RetiredHeight = blockHeight
	return nil
}

func (s *ChainState) applyAppealAttestation(tx Transaction, sender *Account, blockHeight uint64) error {
	var p AppealAttestationPayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode appeal_attestation payload: %w", err)
	}
	attID := strings.TrimSpace(p.AttestationID)
	att, ok := s.Attestations[attID]
	if !ok {
		return fmt.Errorf("attestation %q not found", attID)
	}
	if att.Status != AttestationStatusPending {
		return fmt.Errorf("attestation %q cannot be appealed (status: %s)", attID, att.Status)
	}
	if blockHeight >= att.AppealDeadlineHeight {
		return fmt.Errorf("appeal window for attestation %q closed at height %d (current height %d)", attID, att.AppealDeadlineHeight, blockHeight)
	}
	if strings.TrimSpace(p.Reason) == "" {
		return errors.New("appeal reason is required")
	}
	if p.Bond < s.MinAuditorBond {
		return fmt.Errorf("appeal bond %d is below minimum %d", p.Bond, s.MinAuditorBond)
	}
	totalCost, err := safeAddUint64(tx.Fee, p.Bond)
	if err != nil || sender.Balance < totalCost {
		return fmt.Errorf("insufficient balance for appeal bond: have %d, need %d", sender.Balance, totalCost)
	}
	sender.Balance -= totalCost
	att.Status = AttestationStatusAppealed
	att.Appellant = tx.From
	att.AppealReason = strings.TrimSpace(p.Reason)
	att.AppealBond = p.Bond
	return nil
}

func (s *ChainState) applyFinalizeAttestation(tx Transaction, sender *Account, blockHeight uint64) error {
	var p FinalizeAttestationPayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode finalize_attestation payload: %w", err)
	}
	attID := strings.TrimSpace(p.AttestationID)
	att, ok := s.Attestations[attID]
	if !ok {
		return fmt.Errorf("attestation %q not found", attID)
	}
	if att.Status != AttestationStatusPending {
		return fmt.Errorf("attestation %q cannot be finalized (status: %s)", attID, att.Status)
	}
	if blockHeight < att.AppealDeadlineHeight {
		return fmt.Errorf("attestation %q appeal window open until height %d (current height %d)", attID, att.AppealDeadlineHeight, blockHeight)
	}
	sender.Balance -= tx.Fee
	att.Status = AttestationStatusFinalized
	att.FinalizedHeight = blockHeight
	// Award finalized assurance reputation bonus to auditor.
	auditor := s.getOrCreateAccount(att.Auditor)
	auditor.Reputation++
	return nil
}

func (s *ChainState) applyResolveAppeal(tx Transaction, sender *Account, blockHeight uint64) error {
	var p ResolveAppealPayload
	if err := json.Unmarshal(tx.Payload, &p); err != nil {
		return fmt.Errorf("decode resolve_appeal payload: %w", err)
	}
	if !s.isActiveValidatorAddress(tx.From) {
		return fmt.Errorf("only an active validator may resolve attestation appeals")
	}
	attID := strings.TrimSpace(p.AttestationID)
	att, ok := s.Attestations[attID]
	if !ok {
		return fmt.Errorf("attestation %q not found", attID)
	}
	if att.Status != AttestationStatusAppealed {
		return fmt.Errorf("attestation %q is not under appeal (status: %s)", attID, att.Status)
	}
	sender.Balance -= tx.Fee
	att.ResolutionNotes = strings.TrimSpace(p.ResolutionNotes)
	treasury := s.getOrCreateAccount(TreasuryAddress)

	if p.Uphold {
		// Appeal upheld: revoke attestation, refund appellant bond, slash auditor bond to treasury.
		att.Status = AttestationStatusRevoked
		appellant := s.getOrCreateAccount(att.Appellant)
		appellant.Balance += att.AppealBond
		treasury.Balance += att.Bond
	} else {
		// Appeal rejected: finalize attestation, route appellant bond to treasury, award auditor bonus.
		att.Status = AttestationStatusFinalized
		att.FinalizedHeight = blockHeight
		treasury.Balance += att.AppealBond
		auditor := s.getOrCreateAccount(att.Auditor)
		auditor.Reputation++
	}
	return nil
}

func (s *ChainState) isActiveValidatorAddress(addr string) bool {
	for _, v := range s.Validators {
		if v != nil && v.Active && v.Address == addr {
			return true
		}
	}
	return false
}
