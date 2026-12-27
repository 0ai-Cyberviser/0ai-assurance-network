package chain

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

const prometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

// PrometheusMetrics renders live node, consensus, governance, registry, and snapshot metrics
// in standard Prometheus text exposition format (0.0.4).
func (n *Node) PrometheusMetrics() string {
	n.mu.RLock()
	height := n.state.Height
	committedTxs := len(n.txIndex)
	mempoolSize := len(n.mempool)
	peerCount := len(n.peers)
	activeVals := len(ActiveValidators(n.state.Validators))
	totalPower := TotalVotingPower(n.state.Validators)
	quorumPower := QuorumVotingPower(totalPower)
	var treasuryBal uint64
	if acc, ok := n.state.Accounts[TreasuryAddress]; ok {
		treasuryBal = acc.Balance
	}
	paused := 0
	if n.state.Paused {
		paused = 1
	}
	servicesTotal := len(n.state.Services)
	releasesTotal := len(n.state.Releases)
	attestationsTotal := len(n.state.Attestations)
	proposalsTotal := len(n.state.Proposals)
	uptime := time.Since(n.startedAt).Seconds()
	if uptime < 0 {
		uptime = 0
	}
	store := n.store
	n.mu.RUnlock()

	snaps, _ := store.ListSnapshots()
	snapshotsTotal := len(snaps)

	var b strings.Builder
	writeGauge := func(name, help string, val any) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, val)
	}
	writeCounter := func(name, help string, val any) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %v\n", name, help, name, name, val)
	}

	writeGauge("zeroai_chain_height", "Current committed block height of the 0AI Assurance Network node.", height)
	writeCounter("zeroai_chain_committed_txs_total", "Total number of committed transactions indexed by this node.", committedTxs)
	writeGauge("zeroai_chain_mempool_size", "Current number of pending transactions in the mempool.", mempoolSize)
	writeGauge("zeroai_chain_peers_connected", "Number of connected P2P peers.", peerCount)
	writeGauge("zeroai_chain_validators_active", "Number of active validators with voting power > 0.", activeVals)
	writeGauge("zeroai_chain_voting_power_total", "Total active validator voting power.", totalPower)
	writeGauge("zeroai_chain_voting_power_quorum", "Required 2/3+1 BFT quorum voting power.", quorumPower)
	writeGauge("zeroai_chain_treasury_u0aig", "Current on-chain treasury balance in base denom u0aig.", treasuryBal)
	writeGauge("zeroai_chain_paused", "Emergency pause state of the chain (1 = paused, 0 = active).", paused)
	writeGauge("zeroai_chain_services_total", "Total number of registered governed AI services.", servicesTotal)
	writeGauge("zeroai_chain_releases_total", "Total number of governed service releases.", releasesTotal)
	writeGauge("zeroai_chain_attestations_total", "Total number of on-chain assurance attestations.", attestationsTotal)
	writeGauge("zeroai_chain_proposals_total", "Total number of on-chain governance proposals.", proposalsTotal)
	writeGauge("zeroai_chain_snapshots_total", "Total number of persisted verifiable state snapshots on disk.", snapshotsTotal)
	writeGauge("zeroai_chain_uptime_seconds", "Node process uptime in seconds.", fmt.Sprintf("%.3f", uptime))

	return b.String()
}

// MetricsHandler returns an HTTP handler serving Prometheus /metrics.
func (n *Node) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", n.handleMetrics)
	return mux
}

func (n *Node) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeRPCError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", prometheusContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(n.PrometheusMetrics()))
}
