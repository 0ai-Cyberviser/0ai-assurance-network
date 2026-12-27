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

// NodeStatus summarizes live node and chain state for RPC and CLI queries.
type NodeStatus struct {
	ChainID          string `json:"chain_id"`
	BaseDenom        string `json:"base_denom"`
	Height           uint64 `json:"height"`
	LastBlockHash    string `json:"last_block_hash"`
	StateRoot        string `json:"state_root"`
	Proposer         string `json:"proposer"`
	MempoolSize      int    `json:"mempool_size"`
	AccountCount     int    `json:"account_count"`
	ValidatorCount   int    `json:"validator_count"`
	ProposalCount    int    `json:"proposal_count"`
	AttestationCount int    `json:"attestation_count"`
}

// Node runs the 0AI Assurance Network appchain engine, mempool, block producer, and HTTP JSON-RPC server.
type Node struct {
	mu       sync.RWMutex
	store    *Store
	state    *ChainState
	blocks   []Block
	proposer KeyPair
	mempool  []Transaction
	memSet   map[string]struct{}
	txIndex  map[string]TxLocation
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
		store:    store,
		state:    state,
		blocks:   blocks,
		proposer: proposer,
		mempool:  make([]Transaction, 0),
		memSet:   make(map[string]struct{}),
		txIndex:  txIndex,
	}, nil
}

// Status returns a snapshot of the node's current chain status.
func (n *Node) Status() (NodeStatus, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	root, err := n.state.StateRoot()
	if err != nil {
		return NodeStatus{}, err
	}
	return NodeStatus{
		ChainID:          n.state.ChainID,
		BaseDenom:        n.state.BaseDenom,
		Height:           n.state.Height,
		LastBlockHash:    n.state.LastBlockHash,
		StateRoot:        root,
		Proposer:         n.proposer.Address,
		MempoolSize:      len(n.mempool),
		AccountCount:     len(n.state.Accounts),
		ValidatorCount:   len(n.state.Validators),
		ProposalCount:    len(n.state.Proposals),
		AttestationCount: len(n.state.Attestations),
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

// ProduceBlock drains the mempool, executes valid transactions, signs a new block, and persists it to disk.
// When allowEmpty is false and the mempool is empty, ProduceBlock returns (nil, nil).
func (n *Node) ProduceBlock(allowEmpty bool) (*Block, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if !allowEmpty && len(n.mempool) == 0 {
		return nil, nil
	}

	nextHeight := n.state.Height + 1
	blockTime := time.Now().UTC().Format(time.RFC3339Nano)
	nextState := n.state.Clone()

	included := make([]Transaction, 0, len(n.mempool))
	for _, tx := range n.mempool {
		txSim := nextState.Clone()
		if err := txSim.ApplyTransaction(tx, nextHeight, blockTime); err != nil {
			continue
		}
		nextState = txSim
		included = append(included, tx)
	}

	// Always clear processed mempool entries.
	n.mempool = n.mempool[:0]
	n.memSet = make(map[string]struct{})

	if !allowEmpty && len(included) == 0 {
		return nil, nil
	}

	stateRoot, err := nextState.StateRoot()
	if err != nil {
		return nil, fmt.Errorf("compute state root: %w", err)
	}

	block := Block{
		Header: BlockHeader{
			Height:    nextHeight,
			ChainID:   n.state.ChainID,
			Timestamp: blockTime,
			PrevHash:  n.state.LastBlockHash,
			StateRoot: stateRoot,
		},
		Transactions: included,
	}
	if err := block.Sign(n.proposer); err != nil {
		return nil, fmt.Errorf("sign block %d: %w", nextHeight, err)
	}

	nextState.Height = nextHeight
	nextState.LastBlockHash = block.Hash

	if err := n.store.AppendBlock(block, nextState); err != nil {
		return nil, err
	}

	n.state = nextState
	n.blocks = append(n.blocks, block)
	for idx, tx := range block.Transactions {
		n.txIndex[tx.Hash] = TxLocation{Height: block.Header.Height, Index: idx}
	}

	cp := block
	return &cp, nil
}

// GetBlock returns a copy of the block at height.
func (n *Node) GetBlock(height uint64) (Block, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if height >= uint64(len(n.blocks)) {
		return Block{}, false
	}
	return n.blocks[height], true
}

// StateSnapshot returns a deep copy of the current ChainState.
func (n *Node) StateSnapshot() *ChainState {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.state.Clone()
}

// HTTPHandler builds the JSON-RPC / REST HTTP handler for the node.
func (n *Node) HTTPHandler() http.Handler {
	mux := http.NewServeMux()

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
		b, err := n.ProduceBlock(allowEmpty)
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if b == nil {
			writeRPCJSON(w, http.StatusOK, map[string]any{"produced": false, "reason": "mempool empty"})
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
			if loc, ok := n.txIndex[hash]; ok {
				tx := n.blocks[loc.Height].Transactions[loc.Index]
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
			resp := map[string]any{
				"accepted": true,
				"tx_hash":  txHash,
			}
			if r.URL.Query().Get("commit") == "true" {
				b, err := n.ProduceBlock(false)
				if err != nil {
					writeRPCError(w, http.StatusInternalServerError, err.Error())
					return
				}
				if b != nil {
					resp["committed"] = true
					resp["block_height"] = b.Header.Height
					resp["block_hash"] = b.Hash
					resp["state_root"] = b.Header.StateRoot
				}
			}
			writeRPCJSON(w, http.StatusAccepted, resp)

		default:
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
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

// Serve runs the HTTP JSON-RPC server and optional background block producer until ctx is canceled.
func (n *Node) Serve(ctx context.Context, rpcAddr string, blockTime time.Duration, onListen func(net.Addr)) error {
	ln, err := net.Listen("tcp", rpcAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", rpcAddr, err)
	}
	if onListen != nil {
		onListen(ln.Addr())
	}

	srv := &http.Server{
		Handler:           n.HTTPHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if blockTime > 0 {
		ticker = time.NewTicker(blockTime)
		tickCh = ticker.C
		defer ticker.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			return nil
		case err := <-errCh:
			return err
		case <-tickCh:
			_, _ = n.ProduceBlock(false)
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
