# 0AI Assurance Network — Genesis Ceremony & Validator Onboarding Runbook

**Chain ID:** `0ai-assurance-1`  
**Binary:** `0aid`  
**Base Denom:** `u0aig` (display: `0AIG`, reputation: `0AIR`)

---

## 1. 7-Validator Genesis Ceremony

The canonical permissioned testnet topology (`config/network-topology.json`) defines 7 validators (`val-1`..`val-7`) with voting powers `20 / 15 / 15 / 15 / 12 / 12 / 11 = 100` and strict BFT quorum `67`.

### Step 1: Build `0aid`
```bash
go build -o ./bin/0aid ./cmd/0aid
```

### Step 2: Initialize Shared Genesis & Validator Keys
```bash
./bin/0aid localnet init \
  --home /var/lib/0ai-localnet \
  --root . \
  --validators 7 \
  --base-rpc-port 26657 \
  --base-p2p-port 26656
```

Verify that all 7 operators confirm the exact same `genesis_hash` and `state_root` printed in `/var/lib/0ai-localnet/localnet.json` and pass offline verification:
```bash
./bin/0aid localnet verify --home /var/lib/0ai-localnet
```

### Step 3: Launch Validators with P2P & Prometheus Metrics
Each operator starts their node with dedicated RPC, P2P, and Prometheus ports (matching `config/network-topology.json`):
```bash
./bin/0aid node start \
  --home /var/lib/0ai-localnet/val-1 \
  --rpc-addr 0.0.0.0:26657 \
  --p2p-listen 0.0.0.0:26656 \
  --metrics-listen 127.0.0.1:26660 \
  --peers "http://10.20.0.12:27656,http://10.20.0.13:28656,..." \
  --block-time 2s
```

Confirm full-mesh connectivity and readiness:
```bash
PYTHONPATH=src python3 -m assurancectl.chain_rpc --rpc http://127.0.0.1:26657 readiness
curl -s http://127.0.0.1:26660/metrics | grep zeroai_chain_
```

---

## 2. Fast State-Sync Validator Onboarding

New validators can join an active chain without replaying full block history from height 0 using Ed25519-signed verifiable state snapshots.

### Step 1: Create a Signed Snapshot on an Active Validator
```bash
curl -X POST http://127.0.0.1:26657/snapshot/create
# Or offline:
./bin/0aid node snapshot create --home /var/lib/0ai-localnet/val-1
```

### Step 2: Generate New Validator Key & Fast State-Sync
```bash
./bin/0aid keys new --name validator-8 --out /var/lib/0ai-val8/operator.json
./bin/0aid node sync-snapshot \
  --rpc http://10.20.0.11:26657 \
  --home /var/lib/0ai-val8 \
  --key /var/lib/0ai-val8/operator.json
```
`sync-snapshot` fetches `/genesis` and the latest signed `/snapshot`, cryptographically verifies `state_root`, `snapshot_hash`, and the active-validator Ed25519 signature, and bootstraps `/var/lib/0ai-val8` directly at the snapshot height.

### Step 3: Start Synced Node & Register On-Chain
```bash
./bin/0aid node start \
  --home /var/lib/0ai-val8 \
  --rpc-addr 127.0.0.1:33657 \
  --p2p-listen 0.0.0.0:33656 \
  --metrics-listen 127.0.0.1:33660 \
  --peers "http://10.20.0.11:26656"

# Once funded with >= min_self_bond (500000000 u0aig), register as an active validator:
./bin/0aid tx validator-update \
  --key /var/lib/0ai-val8/operator.json \
  --id val-8 \
  --moniker validator-8 \
  --voting-power 10 \
  --self-bond 500000000 \
  --active=true \
  --rpc http://127.0.0.1:33657 \
  --commit
```

---

## 3. Observability & Explorer Queries

- **Prometheus Scrape Target:** `GET /metrics` (on `--metrics-listen` or `--rpc-addr`) exposes `zeroai_chain_height`, `zeroai_chain_committed_txs_total`, `zeroai_chain_mempool_size`, `zeroai_chain_peers_connected`, `zeroai_chain_validators_active`, `zeroai_chain_voting_power_total`, `zeroai_chain_voting_power_quorum`, `zeroai_chain_treasury_u0aig`, `zeroai_chain_paused`, `zeroai_chain_services_total`, `zeroai_chain_releases_total`, `zeroai_chain_attestations_total`, `zeroai_chain_proposals_total`, `zeroai_chain_snapshots_total`, and `zeroai_chain_uptime_seconds`.
- **Indexer / Audit Trail CLI:**
  ```bash
  PYTHONPATH=src python3 -m assurancectl.chain_rpc --rpc http://127.0.0.1:26657 index-txs --address 0ai1... --tx-type transfer
  PYTHONPATH=src python3 -m assurancectl.chain_rpc --rpc http://127.0.0.1:26657 index-attestations --service-id svc-router --status finalized
  PYTHONPATH=src python3 -m assurancectl.chain_rpc --rpc http://127.0.0.1:26657 index-proposals --status passed --action signer_rotation
  ```

---

## 4. Emergency Pause & Checkpoint Signer Rotation Incident Response

1. **Emergency Pause:** submit a `safety_council` proposal with `--action emergency_pause`, vote, tally, and run `0aid tx gov-execute --proposal-id <id>`. While `zeroai_chain_paused == 1`, all non-governance state-mutating transactions are deterministically rejected while governance remains operational.
2. **Checkpoint Signer Rotation:** submit `--action signer_rotation --signers <csv> --policy-digest <sha256> --receipt-id <id>`, pass, and execute. Confirm via `GET /gov/signers`.
3. **Resume Operations:** execute an `emergency_unpause` governance proposal and verify `readiness` returns `"ready": true`.
