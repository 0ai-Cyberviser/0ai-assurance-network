package chain

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// IndexedTx is a committed transaction enriched with block metadata for explorer/audit queries.
type IndexedTx struct {
	Height    uint64          `json:"height"`
	BlockHash string          `json:"block_hash"`
	Timestamp string          `json:"timestamp"`
	TxHash    string          `json:"tx_hash"`
	Type      string          `json:"type"`
	From      string          `json:"from"`
	Nonce     uint64          `json:"nonce"`
	Fee       uint64          `json:"fee"`
	Payload   json.RawMessage `json:"payload"`
}

// txMentionsAddress checks whether tx.From or common recipient/subject fields in tx.Payload match addr.
func txMentionsAddress(tx Transaction, addr string) bool {
	if tx.From == addr {
		return true
	}
	if len(tx.Payload) == 0 {
		return false
	}
	var fields map[string]any
	if err := json.Unmarshal(tx.Payload, &fields); err != nil {
		return false
	}
	for _, key := range []string{"to", "recipient", "auditor", "owner", "proposer", "validator"} {
		if v, ok := fields[key].(string); ok && v == addr {
			return true
		}
	}
	if act, ok := fields["action"].(map[string]any); ok {
		if v, ok := act["recipient"].(string); ok && v == addr {
			return true
		}
	}
	return false
}

// registerIndexerRoutes attaches /indexer/txs, /indexer/attestations, and /indexer/proposals to mux.
func (n *Node) registerIndexerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/indexer/txs", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		addrFilter := strings.TrimSpace(r.URL.Query().Get("address"))
		typeFilter := strings.TrimSpace(r.URL.Query().Get("type"))
		offset := 0
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				writeRPCError(w, http.StatusBadRequest, "invalid offset")
				return
			}
			offset = v
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 || v > 500 {
				writeRPCError(w, http.StatusBadRequest, "invalid limit (1..500)")
				return
			}
			limit = v
		}

		n.mu.RLock()
		matched := make([]IndexedTx, 0)
		for _, blk := range n.blocks {
			for _, tx := range blk.Transactions {
				if typeFilter != "" && tx.Type != typeFilter {
					continue
				}
				if addrFilter != "" && !txMentionsAddress(tx, addrFilter) {
					continue
				}
				matched = append(matched, IndexedTx{
					Height:    blk.Header.Height,
					BlockHash: blk.Hash,
					Timestamp: blk.Header.Timestamp,
					TxHash:    tx.Hash,
					Type:      tx.Type,
					From:      tx.From,
					Nonce:     tx.Nonce,
					Fee:       tx.Fee,
					Payload:   tx.Payload,
				})
			}
		}
		n.mu.RUnlock()

		total := len(matched)
		start := offset
		if start > total {
			start = total
		}
		end := start + limit
		if end > total {
			end = total
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"total":  total,
			"offset": start,
			"limit":  limit,
			"txs":    matched[start:end],
		})
	})

	mux.HandleFunc("/indexer/attestations", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		svcFilter := strings.TrimSpace(r.URL.Query().Get("service_id"))
		digestFilter := strings.TrimSpace(r.URL.Query().Get("artifact_digest"))
		auditorFilter := strings.TrimSpace(r.URL.Query().Get("auditor"))
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))

		snap := n.StateSnapshot()
		out := make([]Attestation, 0, len(snap.Attestations))
		for _, a := range snap.Attestations {
			if svcFilter != "" && a.ServiceID != svcFilter {
				continue
			}
			if digestFilter != "" && a.ArtifactDigest != digestFilter {
				continue
			}
			if auditorFilter != "" && a.Auditor != auditorFilter {
				continue
			}
			if statusFilter != "" && a.Status != statusFilter {
				continue
			}
			out = append(out, *a)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"total":        len(out),
			"attestations": out,
		})
	})

	mux.HandleFunc("/indexer/proposals", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		actionFilter := strings.TrimSpace(r.URL.Query().Get("action"))
		proposerFilter := strings.TrimSpace(r.URL.Query().Get("proposer"))

		snap := n.StateSnapshot()
		out := make([]Proposal, 0, len(snap.Proposals))
		for _, p := range snap.Proposals {
			if statusFilter != "" && p.Status != statusFilter {
				continue
			}
			if proposerFilter != "" && p.Proposer != proposerFilter {
				continue
			}
			if actionFilter != "" {
				if p.Action == nil || p.Action.Type != actionFilter {
					continue
				}
			}
			out = append(out, *p)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		writeRPCJSON(w, http.StatusOK, map[string]any{
			"total":     len(out),
			"proposals": out,
		})
	})
}
