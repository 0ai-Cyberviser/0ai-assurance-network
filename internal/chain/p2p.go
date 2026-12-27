package chain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ErrHeightGap indicates a received block is ahead of localHeight+1 and requires catch-up sync.
var ErrHeightGap = errors.New("block height gap detected")

// PeerInfo advertises a node's identity, chain/genesis commitment, and current height during P2P handshakes.
type PeerInfo struct {
	NodeID      string `json:"node_id"`
	Address     string `json:"address"`
	P2PURL      string `json:"p2p_url"`
	ChainID     string `json:"chain_id"`
	GenesisHash string `json:"genesis_hash"`
	Height      uint64 `json:"height"`
}

// HandshakeResponse returns the remote peer's info plus its known peers for seed discovery.
type HandshakeResponse struct {
	Peer  PeerInfo   `json:"peer"`
	Peers []PeerInfo `json:"peers"`
}

// ProposeRequest is sent by the weighted round-robin proposer to peers to collect BFT precommit votes.
type ProposeRequest struct {
	Round uint32 `json:"round"`
	Block Block  `json:"block"`
}

// BlocksSyncResponse is returned by GET /p2p/blocks for catch-up sync.
type BlocksSyncResponse struct {
	From   uint64  `json:"from"`
	Tip    uint64  `json:"tip"`
	Blocks []Block `json:"blocks"`
}

// ConsensusStatus exposes active validators, voting power, quorum threshold, and next proposer.
type ConsensusStatus struct {
	ChainID           string      `json:"chain_id"`
	Height            uint64      `json:"height"`
	Round             uint32      `json:"round"`
	TotalVotingPower  uint64      `json:"total_voting_power"`
	QuorumVotingPower uint64      `json:"quorum_voting_power"`
	NextProposer      string      `json:"next_proposer"`
	NextProposerID    string      `json:"next_proposer_id"`
	ActiveValidators  []Validator `json:"active_validators"`
}

// SetP2PURL sets the advertised P2P base URL for this node (e.g. http://127.0.0.1:26656).
func (n *Node) SetP2PURL(rawURL string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.p2pURL = normalizeURL(rawURL)
}

// LocalPeerInfo returns this node's current PeerInfo.
func (n *Node) LocalPeerInfo() PeerInfo {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return PeerInfo{
		NodeID:      n.proposer.Address,
		Address:     n.proposer.Address,
		P2PURL:      n.p2pURL,
		ChainID:     n.state.ChainID,
		GenesisHash: n.genesisHash,
		Height:      n.state.Height,
	}
}

// Peers returns a sorted snapshot of all known peers.
func (n *Node) Peers() []PeerInfo {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]PeerInfo, 0, len(n.peers))
	for _, p := range n.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].P2PURL < out[j].P2PURL })
	return out
}

// ConsensusSnapshot returns the current BFT consensus status.
func (n *Node) ConsensusSnapshot() ConsensusStatus {
	n.mu.RLock()
	defer n.mu.RUnlock()
	active := ActiveValidators(n.state.Validators)
	total := TotalVotingPower(n.state.Validators)
	quorum := QuorumVotingPower(total)
	nextHeight := n.state.Height + 1
	nextProp, _ := SelectProposer(n.state.Validators, nextHeight, n.round)
	return ConsensusStatus{
		ChainID:           n.state.ChainID,
		Height:            n.state.Height,
		Round:             n.round,
		TotalVotingPower:  total,
		QuorumVotingPower: quorum,
		NextProposer:      nextProp.Address,
		NextProposerID:    nextProp.ID,
		ActiveValidators:  active,
	}
}

// ConnectPeer performs a P2P handshake with peerURL, enforcing matching chain_id and genesis_hash,
// registers the peer, and recursively learns peers advertised by seeds (single hop).
func (n *Node) ConnectPeer(peerURL string) error {
	cleanURL := normalizeURL(peerURL)
	if cleanURL == "" {
		return errors.New("empty peer url")
	}
	local := n.LocalPeerInfo()
	if cleanURL == local.P2PURL {
		return nil
	}

	var resp HandshakeResponse
	if err := n.p2pPostJSON(cleanURL+"/p2p/handshake", local, &resp); err != nil {
		return fmt.Errorf("handshake with %s: %w", cleanURL, err)
	}
	if err := n.validateAndRegisterPeer(resp.Peer, cleanURL); err != nil {
		return err
	}

	// Register discovered peers from seed/peer response (best effort).
	for _, discovered := range resp.Peers {
		dURL := normalizeURL(discovered.P2PURL)
		if dURL == "" || dURL == local.P2PURL || dURL == cleanURL {
			continue
		}
		if discovered.ChainID == local.ChainID && discovered.GenesisHash == local.GenesisHash {
			n.mu.Lock()
			if _, exists := n.peers[dURL]; !exists {
				discovered.P2PURL = dURL
				n.peers[dURL] = discovered
			}
			n.mu.Unlock()
		}
	}
	return nil
}

func (n *Node) validateAndRegisterPeer(remote PeerInfo, fallbackURL string) error {
	local := n.LocalPeerInfo()
	if remote.ChainID != local.ChainID {
		return fmt.Errorf("peer chain_id mismatch: got %q, expected %q", remote.ChainID, local.ChainID)
	}
	if remote.GenesisHash != local.GenesisHash {
		return fmt.Errorf("peer genesis_hash mismatch: got %q, expected %q", remote.GenesisHash, local.GenesisHash)
	}
	pURL := normalizeURL(remote.P2PURL)
	if pURL == "" {
		pURL = normalizeURL(fallbackURL)
	}
	if pURL == "" || pURL == local.P2PURL {
		return nil
	}
	remote.P2PURL = pURL
	n.mu.Lock()
	n.peers[pURL] = remote
	n.mu.Unlock()
	return nil
}

// EvaluateProposal validates a proposed block for (localHeight+1, round) and signs a BFT PrecommitVote.
func (n *Node) EvaluateProposal(req ProposeRequest) (PrecommitVote, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	expectedHeight := n.state.Height + 1
	b := req.Block
	if b.Header.Height != expectedHeight {
		return PrecommitVote{}, fmt.Errorf("proposal height %d does not match expected %d", b.Header.Height, expectedHeight)
	}
	if b.Header.ChainID != n.state.ChainID {
		return PrecommitVote{}, fmt.Errorf("proposal chain_id %q does not match %q", b.Header.ChainID, n.state.ChainID)
	}
	if b.Header.PrevHash != n.state.LastBlockHash {
		return PrecommitVote{}, fmt.Errorf("proposal prev_hash mismatch")
	}
	if err := b.VerifyIntegrity(); err != nil {
		return PrecommitVote{}, err
	}

	expectedProposer, err := SelectProposer(n.state.Validators, b.Header.Height, req.Round)
	if err != nil {
		return PrecommitVote{}, err
	}
	if b.Header.Proposer != expectedProposer.Address {
		return PrecommitVote{}, fmt.Errorf("proposal proposer %s does not match expected %s for (height=%d, round=%d)",
			b.Header.Proposer, expectedProposer.Address, b.Header.Height, req.Round)
	}

	// Ensure this node is an active validator before signing a precommit.
	isActiveVal := false
	for _, v := range ActiveValidators(n.state.Validators) {
		if v.Address == n.proposer.Address {
			isActiveVal = true
			break
		}
	}
	if !isActiveVal {
		return PrecommitVote{}, errors.New("local node is not an active validator")
	}

	// Deterministically simulate all transactions and verify StateRoot.
	sim := n.state.Clone()
	for idx, tx := range b.Transactions {
		if err := sim.ApplyTransaction(tx, b.Header.Height, b.Header.Timestamp); err != nil {
			return PrecommitVote{}, fmt.Errorf("proposal tx %d failed execution: %w", idx, err)
		}
	}
	computedRoot, err := sim.StateRoot()
	if err != nil {
		return PrecommitVote{}, err
	}
	if b.Header.StateRoot != computedRoot {
		return PrecommitVote{}, fmt.Errorf("proposal state_root mismatch: got %s, expected %s", b.Header.StateRoot, computedRoot)
	}

	return SignPrecommit(n.state.ChainID, b.Header.Height, req.Round, b.Hash, n.proposer)
}

// ApplyCommittedBlock verifies a finalized block (including its BFT CommitCertificate and state transition)
// and durably commits it to disk and memory. Returns nil if height <= localHeight (idempotent).
func (n *Node) ApplyCommittedBlock(block Block) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	if block.Header.Height <= n.state.Height {
		return nil
	}
	if block.Header.Height != n.state.Height+1 {
		return fmt.Errorf("%w: got height %d, local height %d", ErrHeightGap, block.Header.Height, n.state.Height)
	}
	if block.Header.ChainID != n.state.ChainID {
		return fmt.Errorf("block chain_id %q does not match %q", block.Header.ChainID, n.state.ChainID)
	}
	if block.Header.PrevHash != n.state.LastBlockHash {
		return fmt.Errorf("block %d prev_hash mismatch", block.Header.Height)
	}
	if err := block.VerifyIntegrity(); err != nil {
		return err
	}

	activeCount := len(ActiveValidators(n.state.Validators))
	if block.Commit != nil {
		if err := VerifyCommitCertificate(block.Commit, block, n.state.Validators); err != nil {
			return err
		}
		expectedProposer, err := SelectProposer(n.state.Validators, block.Header.Height, block.Commit.Round)
		if err != nil {
			return err
		}
		if block.Header.Proposer != expectedProposer.Address {
			return fmt.Errorf("block %d proposer %s does not match expected %s (round %d)",
				block.Header.Height, block.Header.Proposer, expectedProposer.Address, block.Commit.Round)
		}
	} else if activeCount > 1 {
		return fmt.Errorf("block %d missing BFT commit certificate for %d active validators", block.Header.Height, activeCount)
	}

	nextState := n.state.Clone()
	for idx, tx := range block.Transactions {
		if err := nextState.ApplyTransaction(tx, block.Header.Height, block.Header.Timestamp); err != nil {
			return fmt.Errorf("block %d tx %d failed execution: %w", block.Header.Height, idx, err)
		}
	}
	computedRoot, err := nextState.StateRoot()
	if err != nil {
		return err
	}
	if block.Header.StateRoot != computedRoot {
		return fmt.Errorf("block %d state_root mismatch: got %s, expected %s", block.Header.Height, block.Header.StateRoot, computedRoot)
	}

	nextState.Height = block.Header.Height
	nextState.LastBlockHash = block.Hash
	if err := n.store.AppendBlock(block, nextState); err != nil {
		return err
	}

	n.state = nextState
	n.blocks = append(n.blocks, block)
	committedHashes := make(map[string]struct{}, len(block.Transactions))
	for idx, tx := range block.Transactions {
		n.txIndex[tx.Hash] = TxLocation{Height: block.Header.Height, Index: idx}
		committedHashes[tx.Hash] = struct{}{}
	}
	if len(committedHashes) > 0 && len(n.mempool) > 0 {
		remaining := n.mempool[:0]
		for _, pending := range n.mempool {
			if _, done := committedHashes[pending.Hash]; done {
				delete(n.memSet, pending.Hash)
				continue
			}
			remaining = append(remaining, pending)
		}
		n.mempool = remaining
	}
	n.round = 0
	return nil
}

// GossipTx broadcasts a transaction to all known peers (best-effort, deduplicated).
func (n *Node) GossipTx(tx Transaction, syncWait bool) {
	peers := n.Peers()
	if len(peers) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		if p.P2PURL == "" {
			continue
		}
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			var ignored map[string]any
			_ = n.p2pPostJSON(target+"/p2p/tx", tx, &ignored)
		}(p.P2PURL)
	}
	if syncWait {
		wg.Wait()
	}
}

// BroadcastBlock gossips a finalized block to all known peers.
func (n *Node) BroadcastBlock(block Block, syncWait bool) {
	peers := n.Peers()
	if len(peers) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		if p.P2PURL == "" {
			continue
		}
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			var ignored map[string]any
			_ = n.p2pPostJSON(target+"/p2p/block", block, &ignored)
		}(p.P2PURL)
	}
	if syncWait {
		wg.Wait()
	}
}

// SyncFromPeers queries known peers and pulls/verifies any missing blocks to catch up to the highest tip.
func (n *Node) SyncFromPeers() (int, error) {
	peers := n.Peers()
	if len(peers) == 0 {
		return 0, nil
	}

	var bestPeer PeerInfo
	localHeight := n.LocalPeerInfo().Height
	bestHeight := localHeight

	for _, p := range peers {
		var info PeerInfo
		if err := n.p2pGetJSON(p.P2PURL+"/p2p/info", &info); err != nil {
			continue
		}
		if info.ChainID != n.state.ChainID || info.GenesisHash != n.genesisHash {
			continue
		}
		info.P2PURL = p.P2PURL
		n.mu.Lock()
		n.peers[p.P2PURL] = info
		n.mu.Unlock()
		if info.Height > bestHeight {
			bestHeight = info.Height
			bestPeer = info
		}
	}

	if bestHeight <= localHeight || bestPeer.P2PURL == "" {
		return 0, nil
	}

	applied := 0
	for {
		curHeight := n.LocalPeerInfo().Height
		if curHeight >= bestHeight {
			break
		}
		from := curHeight + 1
		var resp BlocksSyncResponse
		url := fmt.Sprintf("%s/p2p/blocks?from=%d&limit=50", bestPeer.P2PURL, from)
		if err := n.p2pGetJSON(url, &resp); err != nil {
			return applied, fmt.Errorf("fetch blocks from %s: %w", bestPeer.P2PURL, err)
		}
		if len(resp.Blocks) == 0 {
			break
		}
		for _, blk := range resp.Blocks {
			if err := n.ApplyCommittedBlock(blk); err != nil {
				return applied, fmt.Errorf("apply synced block %d: %w", blk.Header.Height, err)
			}
			applied++
		}
	}
	return applied, nil
}

// registerP2PRoutes attaches all /p2p/* endpoints and /consensus onto mux.
func (n *Node) registerP2PRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/consensus", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeRPCJSON(w, http.StatusOK, n.ConsensusSnapshot())
	})

	mux.HandleFunc("/p2p/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeRPCJSON(w, http.StatusOK, n.LocalPeerInfo())
	})

	mux.HandleFunc("/p2p/peers", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{"peers": n.Peers()})
	})

	mux.HandleFunc("/p2p/handshake", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxTxBodyBytes)
		var remote PeerInfo
		if err := json.NewDecoder(r.Body).Decode(&remote); err != nil {
			writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("invalid handshake payload: %v", err))
			return
		}
		if err := n.validateAndRegisterPeer(remote, ""); err != nil {
			writeRPCError(w, http.StatusConflict, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, HandshakeResponse{
			Peer:  n.LocalPeerInfo(),
			Peers: n.Peers(),
		})
	})

	mux.HandleFunc("/p2p/tx", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxTxBodyBytes)
		var tx Transaction
		if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
			writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("invalid tx json: %v", err))
			return
		}
		// Deduplicate gossip so peers never loop infinitely.
		n.mu.RLock()
		_, inMem := n.memSet[tx.Hash]
		_, committed := n.txIndex[tx.Hash]
		n.mu.RUnlock()
		if inMem || committed {
			writeRPCJSON(w, http.StatusOK, map[string]any{"accepted": false, "duplicate": true, "tx_hash": tx.Hash})
			return
		}
		txHash, err := n.SubmitTx(tx)
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, err.Error())
			return
		}
		go n.GossipTx(tx, false)
		writeRPCJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "tx_hash": txHash})
	})

	mux.HandleFunc("/p2p/propose", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		var req ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("invalid propose payload: %v", err))
			return
		}
		vote, err := n.EvaluateProposal(req)
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, vote)
	})

	mux.HandleFunc("/p2p/block", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		var blk Block
		if err := json.NewDecoder(r.Body).Decode(&blk); err != nil {
			writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("invalid block payload: %v", err))
			return
		}
		prevHeight := n.LocalPeerInfo().Height
		err := n.ApplyCommittedBlock(blk)
		if errors.Is(err, ErrHeightGap) {
			go func() { _, _ = n.SyncFromPeers() }()
			writeRPCJSON(w, http.StatusAccepted, map[string]any{"synced": false, "syncing": true})
			return
		}
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, err.Error())
			return
		}
		if blk.Header.Height > prevHeight {
			go n.BroadcastBlock(blk, false)
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{"committed": true, "height": blk.Header.Height, "hash": blk.Hash})
	})

	mux.HandleFunc("/p2p/blocks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		from := uint64(0)
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
			v, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				writeRPCError(w, http.StatusBadRequest, "invalid from height")
				return
			}
			from = v
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 || v > 200 {
				writeRPCError(w, http.StatusBadRequest, "invalid limit (1..200)")
				return
			}
			limit = v
		}

		n.mu.RLock()
		tip := n.state.Height
		var out []Block
		if from >= n.baseHeight && from <= tip && len(n.blocks) > 0 {
			startIdx := from - n.baseHeight
			endIdx := startIdx + uint64(limit)
			if endIdx > uint64(len(n.blocks)) {
				endIdx = uint64(len(n.blocks))
			}
			out = make([]Block, endIdx-startIdx)
			copy(out, n.blocks[startIdx:endIdx])
		} else {
			out = []Block{}
		}
		n.mu.RUnlock()

		writeRPCJSON(w, http.StatusOK, BlocksSyncResponse{
			From:   from,
			Tip:    tip,
			Blocks: out,
		})
	})
}

func (n *Node) p2pGetJSON(endpoint string, dest any) error {
	resp, err := n.httpClient.Get(endpoint)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("GET %s failed (%d): %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dest != nil {
		return json.Unmarshal(body, dest)
	}
	return nil
}

func (n *Node) p2pPostJSON(endpoint string, payload any, dest any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	resp, err := n.httpClient.Post(endpoint, "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("POST %s failed (%d): %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dest != nil && len(body) > 0 {
		return json.Unmarshal(body, dest)
	}
	return nil
}

func normalizeURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		trimmed = "http://" + trimmed
	}
	return strings.TrimRight(trimmed, "/")
}
