package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxTxBodyBytes = 1 << 20 // 1 MiB

// TxLocation locates a committed transaction inside a block.
type TxLocation struct {
	Height uint64
	Index  int
}

// NodeStatus summarizes live node, P2P, and BFT consensus state for RPC and CLI queries.
type NodeStatus struct {
	ChainID           string `json:"chain_id"`
	BaseDenom         string `json:"base_denom"`
	GenesisHash       string `json:"genesis_hash"`
	Height            uint64 `json:"height"`
	LastBlockHash     string `json:"last_block_hash"`
	StateRoot         string `json:"state_root"`
	Proposer          string `json:"proposer"`
	NextProposer      string `json:"next_proposer"`
	P2PURL            string `json:"p2p_url,omitempty"`
	PeerCount         int    `json:"peer_count"`
	TotalVotingPower  uint64 `json:"total_voting_power"`
	QuorumVotingPower uint64 `json:"quorum_voting_power"`
	MempoolSize       int    `json:"mempool_size"`
	AccountCount      int    `json:"account_count"`
	ValidatorCount    int    `json:"validator_count"`
	ProposalCount     int    `json:"proposal_count"`
	AttestationCount  int    `json:"attestation_count"`
}

// ServeOptions configures the RPC server, optional dedicated P2P server, peers/seeds, and block interval.
type ServeOptions struct {
	RPCAddr     string
	P2PAddr     string
	MetricsAddr string
	P2PURL      string
	Peers       []string
	Seeds       []string
	BlockTime   time.Duration
	OnListen    func(rpcAddr net.Addr, p2pAddr net.Addr)
}

// Node runs the 0AI Assurance Network appchain engine, mempool, BFT block producer, P2P gossip, and HTTP RPC server.
type Node struct {
	mu          sync.RWMutex
	store       *Store
	state       *ChainState
	blocks      []Block
	baseHeight  uint64
	genesisHash string
	startedAt   time.Time
	proposer    KeyPair
	mempool     []Transaction
	memSet      map[string]struct{}
	txIndex     map[string]TxLocation
	peers       map[string]PeerInfo
	p2pURL      string
	round       uint32
	httpClient  *http.Client
}

// OpenNode opens and verifies an initialized chain directory and constructs a runnable Node.
func OpenNode(home string) (*Node, error) {
	store, state, blocks, proposer, err := OpenStore(home)
	if err != nil {
		return nil, err
	}
	txIndex := make(map[string]TxLocation)
	for _, b := range blocks {
		for idx, tx := range b.Transactions {
			txIndex[tx.Hash] = TxLocation{Height: b.Header.Height, Index: idx}
		}
	}
	return &Node{
		store:       store,
		state:       state,
		blocks:      blocks,
		baseHeight:  blocks[0].Header.Height,
		genesisHash: store.LoadGenesisHash(blocks),
		startedAt:   time.Now().UTC(),
		proposer:    proposer,
		mempool:     make([]Transaction, 0),
		memSet:      make(map[string]struct{}),
		txIndex:     txIndex,
		peers:       make(map[string]PeerInfo),
		httpClient:  &http.Client{Timeout: 3 * time.Second},
	}, nil
}

// Status returns a snapshot of the node's current chain, P2P, and BFT consensus status.
func (n *Node) Status() (NodeStatus, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	root, err := n.state.StateRoot()
	if err != nil {
		return NodeStatus{}, err
	}
	totalPower := TotalVotingPower(n.state.Validators)
	quorumPower := QuorumVotingPower(totalPower)
	nextProp, _ := SelectProposer(n.state.Validators, n.state.Height+1, n.round)

	return NodeStatus{
		ChainID:           n.state.ChainID,
		BaseDenom:         n.state.BaseDenom,
		GenesisHash:       n.genesisHash,
		Height:            n.state.Height,
		LastBlockHash:     n.state.LastBlockHash,
		StateRoot:         root,
		Proposer:          n.proposer.Address,
		NextProposer:      nextProp.Address,
		P2PURL:            n.p2pURL,
		PeerCount:         len(n.peers),
		TotalVotingPower:  totalPower,
		QuorumVotingPower: quorumPower,
		MempoolSize:       len(n.mempool),
		AccountCount:      len(n.state.Accounts),
		ValidatorCount:    len(n.state.Validators),
		ProposalCount:     len(n.state.Proposals),
		AttestationCount:  len(n.state.Attestations),
	}, nil
}

// SubmitTx validates a signed transaction against current + pending state and adds it to the mempool.
func (n *Node) SubmitTx(tx Transaction) (string, error) {
	if err := tx.VerifySignature(); err != nil {
		return "", err
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	if tx.ChainID != n.state.ChainID {
		return "", fmt.Errorf("tx chain_id %q does not match node chain_id %q", tx.ChainID, n.state.ChainID)
	}
	if _, dup := n.memSet[tx.Hash]; dup {
		return "", fmt.Errorf("transaction %s is already in mempool", tx.Hash)
	}
	if _, committed := n.txIndex[tx.Hash]; committed {
		return "", fmt.Errorf("transaction %s is already committed", tx.Hash)
	}

	// Simulate pending mempool + incoming tx on cloned state to guarantee validity.
	sim := n.state.Clone()
	nextHeight := n.state.Height + 1
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, pending := range n.mempool {
		_ = sim.ApplyTransaction(pending, nextHeight, now)
	}
	if err := sim.ApplyTransaction(tx, nextHeight, now); err != nil {
		return "", err
	}

	n.mempool = append(n.mempool, tx)
	n.memSet[tx.Hash] = struct{}{}
	return tx.Hash, nil
}

// ProduceBlock proposes, collects >= 2/3+ BFT precommit votes (when multi-validator), seals the CommitCertificate,
// commits the block locally, and broadcasts it to peers.
// When allowEmpty is false and the mempool is empty, ProduceBlock returns (nil, nil).
func (n *Node) ProduceBlock(allowEmpty bool) (*Block, error) {
	n.mu.RLock()
	round := n.round
	n.mu.RUnlock()
	return n.ProduceBlockAtRound(allowEmpty, round)
}

// ProduceBlockAtRound proposes and finalizes a block for (localHeight+1, round) if this node is the expected proposer.
func (n *Node) ProduceBlockAtRound(allowEmpty bool, round uint32) (*Block, error) {
	n.mu.RLock()
	if !allowEmpty && len(n.mempool) == 0 {
		n.mu.RUnlock()
		return nil, nil
	}
	nextHeight := n.state.Height + 1
	activeVals := ActiveValidators(n.state.Validators)
	totalPower := TotalVotingPower(n.state.Validators)
	quorum := QuorumVotingPower(totalPower)
	expectedProposer, err := SelectProposer(n.state.Validators, nextHeight, round)
	if err != nil {
		n.mu.RUnlock()
		return nil, err
	}
	if expectedProposer.Address != n.proposer.Address {
		n.mu.RUnlock()
		return nil, nil
	}

	blockTime := time.Now().UTC().Format(time.RFC3339Nano)
	nextState := n.state.Clone()
	memSnapshot := make([]Transaction, len(n.mempool))
	copy(memSnapshot, n.mempool)
	prevHash := n.state.LastBlockHash
	chainID := n.state.ChainID
	valByAddr := make(map[string]Validator, len(activeVals))
	for _, v := range activeVals {
		valByAddr[v.Address] = v
	}
	peers := make([]PeerInfo, 0, len(n.peers))
	for _, p := range n.peers {
		peers = append(peers, p)
	}
	n.mu.RUnlock()

	included := make([]Transaction, 0, len(memSnapshot))
	for _, tx := range memSnapshot {
		txSim := nextState.Clone()
		if err := txSim.ApplyTransaction(tx, nextHeight, blockTime); err != nil {
			continue
		}
		nextState = txSim
		included = append(included, tx)
	}
	if !allowEmpty && len(included) == 0 {
		return nil, nil
	}

	stateRoot, err := nextState.StateRoot()
	if err != nil {
		return nil, fmt.Errorf("compute state root: %w", err)
	}

	candidate := Block{
		Header: BlockHeader{
			Height:    nextHeight,
			ChainID:   chainID,
			Timestamp: blockTime,
			PrevHash:  prevHash,
			StateRoot: stateRoot,
		},
		Transactions: included,
	}
	if err := candidate.Sign(n.proposer); err != nil {
		return nil, fmt.Errorf("sign block %d: %w", nextHeight, err)
	}

	// Sign our own BFT precommit vote.
	selfVote, err := SignPrecommit(chainID, nextHeight, round, candidate.Hash, n.proposer)
	if err != nil {
		return nil, fmt.Errorf("sign self precommit: %w", err)
	}
	votes := []PrecommitVote{selfVote}
	seenVoters := map[string]struct{}{selfVote.Validator: {}}
	votedPower := valByAddr[selfVote.Validator].VotingPower

	// If more voting power is needed for 2/3+1 BFT quorum, collect precommit votes from peers.
	if votedPower < quorum && len(peers) > 0 {
		req := ProposeRequest{Round: round, Block: candidate}
		voteCh := make(chan PrecommitVote, len(peers))
		var wg sync.WaitGroup
		for _, peer := range peers {
			if peer.P2PURL == "" {
				continue
			}
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				var v PrecommitVote
				if err := n.p2pPostJSON(target+"/p2p/propose", req, &v); err == nil {
					voteCh <- v
				}
			}(peer.P2PURL)
		}
		wg.Wait()
		close(voteCh)

		for v := range voteCh {
			if v.ChainID != chainID || v.Height != nextHeight || v.Round != round || v.BlockHash != candidate.Hash {
				continue
			}
			if _, dup := seenVoters[v.Validator]; dup {
				continue
			}
			val, ok := valByAddr[v.Validator]
			if !ok || !strings.EqualFold(val.PubKey, v.PubKey) {
				continue
			}
			if err := v.Verify(); err != nil {
				continue
			}
			seenVoters[v.Validator] = struct{}{}
			votes = append(votes, v)
			votedPower += val.VotingPower
		}
	}

	if votedPower < quorum {
		n.mu.Lock()
		if n.state.Height+1 == nextHeight && n.round == round {
			n.round++
		}
		n.mu.Unlock()
		return nil, fmt.Errorf("insufficient BFT precommit quorum at height %d round %d: voted_power=%d < quorum=%d",
			nextHeight, round, votedPower, quorum)
	}

	sort.Slice(votes, func(i, j int) bool { return votes[i].Validator < votes[j].Validator })
	candidate.Commit = &CommitCertificate{
		Height:    nextHeight,
		Round:     round,
		BlockHash: candidate.Hash,
		Votes:     votes,
	}

	if err := n.ApplyCommittedBlock(candidate); err != nil {
		return nil, err
	}

	// Broadcast finalized block to all peers.
	n.BroadcastBlock(candidate, true)

	cp := candidate
	return &cp, nil
}

// TriggerBlockCommit commits pending transactions either locally (if this node is the expected proposer)
// or by requesting the expected proposer peer to produce & finalize the next BFT block.
func (n *Node) TriggerBlockCommit(allowEmpty bool) (*Block, error) {
	n.mu.RLock()
	if !allowEmpty && len(n.mempool) == 0 {
		n.mu.RUnlock()
		return nil, nil
	}
	nextHeight := n.state.Height + 1
	startRound := n.round
	activeVals := ActiveValidators(n.state.Validators)
	valMap := make(map[string]*Validator, len(activeVals))
	for i := range activeVals {
		v := activeVals[i]
		valMap[v.ID] = &v
	}
	n.mu.RUnlock()

	maxRounds := uint32(len(activeVals))
	if maxRounds == 0 {
		maxRounds = 1
	}

	peers := n.Peers()
	peerByAddr := make(map[string]string, len(peers))
	for _, p := range peers {
		if p.P2PURL != "" {
			peerByAddr[p.Address] = p.P2PURL
		}
	}

	var lastErr error
	for offset := uint32(0); offset < maxRounds; offset++ {
		r := startRound + offset
		expectedProposer, err := SelectProposer(valMap, nextHeight, r)
		if err != nil {
			return nil, err
		}
		if expectedProposer.Address == n.proposer.Address {
			b, err := n.ProduceBlockAtRound(allowEmpty, r)
			if err == nil && b != nil {
				return b, nil
			}
			if err != nil {
				lastErr = err
			}
			continue
		}
		proposerURL, ok := peerByAddr[expectedProposer.Address]
		if !ok {
			continue
		}
		endpoint := fmt.Sprintf("%s/block/produce?round=%d", proposerURL, r)
		if allowEmpty {
			endpoint += "&empty=true"
		}
		var resp struct {
			Produced bool   `json:"produced"`
			Block    *Block `json:"block"`
		}
		if err := n.p2pPostJSON(endpoint, map[string]any{}, &resp); err != nil {
			lastErr = err
			continue
		}
		if resp.Produced && resp.Block != nil {
			_ = n.ApplyCommittedBlock(*resp.Block)
			return resp.Block, nil
		}
	}
	return nil, lastErr
}

// GetBlock returns a copy of the block at height.
func (n *Node) GetBlock(height uint64) (Block, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if height < n.baseHeight {
		return Block{}, false
	}
	idx := height - n.baseHeight
	if idx >= uint64(len(n.blocks)) {
		return Block{}, false
	}
	return n.blocks[idx], true
}

// StateSnapshot returns a deep copy of the current ChainState.
func (n *Node) StateSnapshot() *ChainState {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.state.Clone()
}

// HTTPHandler builds the JSON-RPC / REST + P2P HTTP handler for the node.
func (n *Node) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	n.registerP2PRoutes(mux)
	n.registerIndexerRoutes(mux)
	mux.HandleFunc("/metrics", n.handleMetrics)

	mux.HandleFunc("/genesis", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		g, err := n.store.LoadGenesis()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, g)
	})

	mux.HandleFunc("/snapshots", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		metas, err := n.store.ListSnapshots()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{"snapshots": metas})
	})

	mux.HandleFunc("/snapshot/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap, path, err := n.CreateAndSaveSnapshot()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"created":       true,
			"height":        snap.Height,
			"block_hash":    snap.BlockHash,
			"state_root":    snap.StateRoot,
			"snapshot_hash": snap.SnapshotHash,
			"signer":        snap.SignerAddress,
			"path":          path,
		})
	})

	mux.HandleFunc("/snapshot", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h, hasH, err := parseOptionalUint64(r.URL.Query().Get("height"))
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, "invalid height")
			return
		}
		var snap StateSnapshot
		if hasH {
			snap, err = n.store.LoadSnapshot(h)
			if err != nil {
				writeRPCError(w, http.StatusNotFound, fmt.Sprintf("snapshot at height %d not found", h))
				return
			}
		} else {
			metas, lerr := n.store.ListSnapshots()
			if lerr != nil || len(metas) == 0 {
				writeRPCError(w, http.StatusNotFound, "no snapshots available; call POST /snapshot/create first")
				return
			}
			snap, err = n.store.LoadSnapshot(metas[len(metas)-1].Height)
			if err != nil {
				writeRPCError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeRPCJSON(w, http.StatusOK, snap)
	})

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		st, err := n.Status()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"chain_id": st.ChainID,
			"height":   st.Height,
		})
	})

	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		st, err := n.Status()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/blocks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		offset := 0
		limit := 50
		if raw := r.URL.Query().Get("offset"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				writeRPCError(w, http.StatusBadRequest, "invalid offset")
				return
			}
			offset = v
		}
		if raw := r.URL.Query().Get("limit"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 || v > 500 {
				writeRPCError(w, http.StatusBadRequest, "invalid limit (1..500)")
				return
			}
			limit = v
		}

		n.mu.RLock()
		total := len(n.blocks)
		start := offset
		if start > total {
			start = total
		}
		end := start + limit
		if end > total {
			end = total
		}
		out := make([]Block, end-start)
		copy(out, n.blocks[start:end])
		n.mu.RUnlock()

		writeRPCJSON(w, http.StatusOK, map[string]any{
			"total":  total,
			"offset": start,
			"limit":  limit,
			"blocks": out,
		})
	})

	mux.HandleFunc("/block/latest", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		n.mu.RLock()
		latest := n.blocks[len(n.blocks)-1]
		n.mu.RUnlock()
		writeRPCJSON(w, http.StatusOK, latest)
	})

	mux.HandleFunc("/block/produce", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		allowEmpty := r.URL.Query().Get("empty") == "true"
		var b *Block
		var err error
		if rawRound := strings.TrimSpace(r.URL.Query().Get("round")); rawRound != "" {
			rv, parseErr := strconv.ParseUint(rawRound, 10, 32)
			if parseErr != nil {
				writeRPCError(w, http.StatusBadRequest, "invalid round")
				return
			}
			b, err = n.ProduceBlockAtRound(allowEmpty, uint32(rv))
		} else {
			b, err = n.TriggerBlockCommit(allowEmpty)
		}
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if b == nil {
			writeRPCJSON(w, http.StatusOK, map[string]any{"produced": false, "reason": "mempool empty or awaiting proposer"})
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{"produced": true, "block": b})
	})

	mux.HandleFunc("/block", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		rawH := strings.TrimSpace(r.URL.Query().Get("height"))
		if rawH == "" {
			n.mu.RLock()
			latest := n.blocks[len(n.blocks)-1]
			n.mu.RUnlock()
			writeRPCJSON(w, http.StatusOK, latest)
			return
		}
		h, err := strconv.ParseUint(rawH, 10, 64)
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, "invalid height")
			return
		}
		b, ok := n.GetBlock(h)
		if !ok {
			writeRPCError(w, http.StatusNotFound, fmt.Sprintf("block %d not found", h))
			return
		}
		writeRPCJSON(w, http.StatusOK, b)
	})

	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := n.StateSnapshot()
		root, err := snap.StateRoot()
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"state_root": root,
			"state":      snap,
		})
	})

	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		addr := strings.TrimSpace(r.URL.Query().Get("address"))
		if err := ValidateAddress(addr); err != nil {
			writeRPCError(w, http.StatusBadRequest, err.Error())
			return
		}
		n.mu.RLock()
		acc, ok := n.state.Accounts[addr]
		var out Account
		if ok {
			out = *acc
		} else {
			out = Account{Address: addr}
		}
		n.mu.RUnlock()
		writeRPCJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("/validators", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		n.mu.RLock()
		vals := make([]Validator, 0, len(n.state.Validators))
		for _, v := range n.state.Validators {
			vals = append(vals, *v)
		}
		n.mu.RUnlock()
		sort.Slice(vals, func(i, j int) bool { return vals[i].ID < vals[j].ID })
		writeRPCJSON(w, http.StatusOK, map[string]any{"validators": vals})
	})

	mux.HandleFunc("/gov/proposals", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		n.mu.RLock()
		props := make([]Proposal, 0, len(n.state.Proposals))
		for _, p := range n.state.Proposals {
			pc := *p
			pc.Votes = make(map[string]VoteRecord, len(p.Votes))
			for k, v := range p.Votes {
				pc.Votes[k] = v
			}
			props = append(props, pc)
		}
		n.mu.RUnlock()
		sort.Slice(props, func(i, j int) bool { return props[i].ID < props[j].ID })
		writeRPCJSON(w, http.StatusOK, map[string]any{"proposals": props})
	})

	mux.HandleFunc("/attestations", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		n.mu.RLock()
		atts := make([]Attestation, 0, len(n.state.Attestations))
		for _, a := range n.state.Attestations {
			atts = append(atts, *a)
		}
		n.mu.RUnlock()
		sort.Slice(atts, func(i, j int) bool { return atts[i].ID < atts[j].ID })
		writeRPCJSON(w, http.StatusOK, map[string]any{"attestations": atts})
	})

	mux.HandleFunc("/tx", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			hash := strings.TrimSpace(r.URL.Query().Get("hash"))
			if hash == "" {
				writeRPCError(w, http.StatusBadRequest, "missing hash query parameter")
				return
			}
			n.mu.RLock()
			if loc, ok := n.txIndex[hash]; ok && loc.Height >= n.baseHeight {
				tx := n.blocks[loc.Height-n.baseHeight].Transactions[loc.Index]
				n.mu.RUnlock()
				writeRPCJSON(w, http.StatusOK, map[string]any{
					"status":       "committed",
					"block_height": loc.Height,
					"tx_index":     loc.Index,
					"tx":           tx,
				})
				return
			}
			for _, pending := range n.mempool {
				if pending.Hash == hash {
					n.mu.RUnlock()
					writeRPCJSON(w, http.StatusOK, map[string]any{
						"status": "pending",
						"tx":     pending,
					})
					return
				}
			}
			n.mu.RUnlock()
			writeRPCError(w, http.StatusNotFound, fmt.Sprintf("transaction %s not found", hash))

		case http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, maxTxBodyBytes)
			var tx Transaction
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&tx); err != nil {
				writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("invalid transaction json: %v", err))
				return
			}
			txHash, err := n.SubmitTx(tx)
			if err != nil {
				writeRPCError(w, http.StatusBadRequest, err.Error())
				return
			}
			commitNow := r.URL.Query().Get("commit") == "true"
			n.GossipTx(tx, commitNow)

			resp := map[string]any{
				"accepted": true,
				"tx_hash":  txHash,
			}
			if commitNow {
				b, err := n.TriggerBlockCommit(false)
				if err != nil {
					writeRPCError(w, http.StatusInternalServerError, err.Error())
					return
				}
				if b != nil {
					resp["committed"] = true
					resp["block_height"] = b.Header.Height
					resp["block_hash"] = b.Hash
					resp["state_root"] = b.Header.StateRoot
					if b.Commit != nil {
						resp["commit_votes"] = len(b.Commit.Votes)
					}
				}
			}
			writeRPCJSON(w, http.StatusAccepted, resp)

		default:
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/params", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := n.StateSnapshot()
		var treasuryBal uint64
		if acc, ok := snap.Accounts[TreasuryAddress]; ok {
			treasuryBal = acc.Balance
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"chain_id":             snap.ChainID,
			"base_denom":           snap.BaseDenom,
			"paused":               snap.Paused,
			"proposal_bond":        snap.ProposalBond,
			"min_self_bond":        snap.MinSelfBond,
			"min_auditor_bond":     snap.MinAuditorBond,
			"appeal_window_blocks": snap.AppealWindowBlocks,
			"fee_split_bps":        snap.FeeSplitBps,
			"treasury_address":     TreasuryAddress,
			"treasury_balance":     treasuryBal,
			"treasury_spends":      snap.TreasurySpends,
		})
	})

	mux.HandleFunc("/gov/signers", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := n.StateSnapshot()
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"signer_epoch":         snap.SignerEpoch,
			"active_signers":       snap.ActiveSigners,
			"signer_policy_digest": snap.SignerPolicyDigest,
			"rotations":            snap.SignerRotations,
		})
	})

	mux.HandleFunc("/registry/services", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := n.StateSnapshot()
		if id := strings.TrimSpace(r.URL.Query().Get("id")); id != "" {
			svc, ok := snap.Services[id]
			if !ok {
				writeRPCError(w, http.StatusNotFound, fmt.Sprintf("service %q not found", id))
				return
			}
			writeRPCJSON(w, http.StatusOK, svc)
			return
		}
		services := make([]ServiceRecord, 0, len(snap.Services))
		for _, svc := range snap.Services {
			services = append(services, *svc)
		}
		sort.Slice(services, func(i, j int) bool { return services[i].ServiceID < services[j].ServiceID })
		writeRPCJSON(w, http.StatusOK, map[string]any{"services": services})
	})

	mux.HandleFunc("/registry/releases", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := n.StateSnapshot()
		filterSvc := strings.TrimSpace(r.URL.Query().Get("service_id"))
		releases := make([]ReleaseRecord, 0, len(snap.Releases))
		for _, rel := range snap.Releases {
			if filterSvc != "" && rel.ServiceID != filterSvc {
				continue
			}
			releases = append(releases, *rel)
		}
		sort.Slice(releases, func(i, j int) bool { return releases[i].Key < releases[j].Key })
		writeRPCJSON(w, http.StatusOK, map[string]any{"releases": releases})
	})

	mux.HandleFunc("/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		n.mu.RLock()
		home := n.store.Home
		n.mu.RUnlock()
		report, err := VerifyChain(home)
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeRPCJSON(w, http.StatusOK, report)
	})

	return mux
}

// Serve runs the HTTP JSON-RPC server (backward-compatible wrapper around ServeWithOptions).
func (n *Node) Serve(ctx context.Context, rpcAddr string, blockTime time.Duration, onListen func(net.Addr)) error {
	return n.ServeWithOptions(ctx, ServeOptions{
		RPCAddr:   rpcAddr,
		BlockTime: blockTime,
		OnListen: func(rpc net.Addr, _ net.Addr) {
			if onListen != nil {
				onListen(rpc)
			}
		},
	})
}

// ServeWithOptions starts the RPC server, optional dedicated P2P server, peer handshakes,
// catch-up sync, and periodic BFT block production until ctx is canceled.
func (n *Node) ServeWithOptions(ctx context.Context, opts ServeOptions) error {
	rpcLn, err := net.Listen("tcp", opts.RPCAddr)
	if err != nil {
		return fmt.Errorf("listen rpc %s: %w", opts.RPCAddr, err)
	}

	var p2pLn net.Listener
	if strings.TrimSpace(opts.P2PAddr) != "" && opts.P2PAddr != opts.RPCAddr {
		p2pLn, err = net.Listen("tcp", opts.P2PAddr)
		if err != nil {
			_ = rpcLn.Close()
			return fmt.Errorf("listen p2p %s: %w", opts.P2PAddr, err)
		}
	}

	advertisedP2P := normalizeURL(opts.P2PURL)
	if advertisedP2P == "" {
		if p2pLn != nil {
			advertisedP2P = "http://" + p2pLn.Addr().String()
		} else {
			advertisedP2P = "http://" + rpcLn.Addr().String()
		}
	}
	n.SetP2PURL(advertisedP2P)

	handler := n.HTTPHandler()
	rpcSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	var p2pSrv *http.Server
	if p2pLn != nil {
		p2pSrv = &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      15 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}

	var metricsLn net.Listener
	var metricsSrv *http.Server
	if strings.TrimSpace(opts.MetricsAddr) != "" && opts.MetricsAddr != opts.RPCAddr {
		metricsLn, err = net.Listen("tcp", opts.MetricsAddr)
		if err != nil {
			_ = rpcLn.Close()
			if p2pLn != nil {
				_ = p2pLn.Close()
			}
			return fmt.Errorf("listen metrics %s: %w", opts.MetricsAddr, err)
		}
		metricsSrv = &http.Server{
			Handler:           n.MetricsHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      15 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}

	errCh := make(chan error, 3)
	go func() {
		if err := rpcSrv.Serve(rpcLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if p2pSrv != nil {
		go func() {
			if err := p2pSrv.Serve(p2pLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}
	if metricsSrv != nil {
		go func() {
			if err := metricsSrv.Serve(metricsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	if opts.OnListen != nil {
		var pAddr net.Addr
		if p2pLn != nil {
			pAddr = p2pLn.Addr()
		}
		opts.OnListen(rpcLn.Addr(), pAddr)
	}

	// Connect to configured seeds and peers asynchronously, then catch up.
	allBootstrap := append(append([]string{}, opts.Seeds...), opts.Peers...)
	connectAll := func() {
		for _, peerURL := range allBootstrap {
			_ = n.ConnectPeer(peerURL)
		}
		_, _ = n.SyncFromPeers()
	}
	if len(allBootstrap) > 0 {
		go connectAll()
	}

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if opts.BlockTime > 0 {
		ticker = time.NewTicker(opts.BlockTime)
		tickCh = ticker.C
		defer ticker.Stop()
	}

	syncInterval := 2 * time.Second
	if opts.BlockTime > 0 && opts.BlockTime < syncInterval {
		syncInterval = opts.BlockTime
	}
	syncTicker := time.NewTicker(syncInterval)
	defer syncTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = rpcSrv.Shutdown(shutdownCtx)
			if p2pSrv != nil {
				_ = p2pSrv.Shutdown(shutdownCtx)
			}
			if metricsSrv != nil {
				_ = metricsSrv.Shutdown(shutdownCtx)
			}
			return nil
		case err := <-errCh:
			return err
		case <-tickCh:
			_, _ = n.ProduceBlock(false)
		case <-syncTicker.C:
			if len(allBootstrap) > 0 {
				connectAll()
			}
		}
	}
}

func writeRPCJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(value)
}

func writeRPCError(w http.ResponseWriter, status int, message string) {
	writeRPCJSON(w, status, map[string]any{"error": message})
}
