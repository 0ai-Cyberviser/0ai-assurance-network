"""Live HTTP JSON-RPC bridge for querying a running 0aid appchain node."""

from __future__ import annotations

import argparse
import json
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any


class ChainRPCError(RuntimeError):
    """Raised when a 0aid HTTP JSON-RPC call fails or returns an error status."""

    def __init__(self, message: str, status_code: int | None = None) -> None:
        super().__init__(message)
        self.status_code = status_code


class ChainRPCClient:
    """Pure-stdlib HTTP JSON client for a running 0aid node."""

    def __init__(self, base_url: str = "http://127.0.0.1:26657", timeout: float = 10.0) -> None:
        cleaned = base_url.strip().rstrip("/")
        if not cleaned.startswith(("http://", "https://")):
            raise ValueError(f"base_url must start with http:// or https://, got {base_url!r}")
        self.base_url = cleaned
        self.timeout = timeout

    def _get(self, path: str, params: dict[str, str] | None = None) -> dict[str, Any]:
        url = f"{self.base_url}{path}"
        if params:
            filtered = {k: v for k, v in params.items() if v}
            if filtered:
                url = f"{url}?{urllib.parse.urlencode(filtered)}"
        req = urllib.request.Request(url, method="GET", headers={"Accept": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read().decode("utf-8")
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace").strip()
            raise ChainRPCError(f"GET {path} failed ({exc.code}): {detail}", status_code=exc.code) from exc
        except urllib.error.URLError as exc:
            raise ChainRPCError(f"GET {path} network error: {exc.reason}") from exc
        try:
            parsed = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise ChainRPCError(f"GET {path} returned invalid JSON: {exc}") from exc
        if not isinstance(parsed, dict):
            raise ChainRPCError(f"GET {path} expected JSON object, got {type(parsed).__name__}")
        return parsed

    def health(self) -> dict[str, Any]:
        return self._get("/health")

    def status(self) -> dict[str, Any]:
        return self._get("/status")

    def params(self) -> dict[str, Any]:
        return self._get("/params")

    def consensus(self) -> dict[str, Any]:
        return self._get("/consensus")

    def validators(self) -> dict[str, Any]:
        return self._get("/validators")

    def proposals(self) -> dict[str, Any]:
        return self._get("/gov/proposals")

    def signers(self) -> dict[str, Any]:
        return self._get("/gov/signers")

    def services(self, service_id: str | None = None) -> dict[str, Any]:
        return self._get("/registry/services", {"id": service_id} if service_id else None)

    def releases(self, service_id: str | None = None) -> dict[str, Any]:
        return self._get("/registry/releases", {"service_id": service_id} if service_id else None)

    def attestations(self) -> dict[str, Any]:
        return self._get("/attestations")

    def verify(self) -> dict[str, Any]:
        return self._get("/verify")

    def metrics(self) -> str:
        url = f"{self.base_url}/metrics"
        req = urllib.request.Request(url, method="GET", headers={"Accept": "text/plain"})
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return resp.read().decode("utf-8")
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace").strip()
            raise ChainRPCError(f"GET /metrics failed ({exc.code}): {detail}", status_code=exc.code) from exc
        except urllib.error.URLError as exc:
            raise ChainRPCError(f"GET /metrics network error: {exc.reason}") from exc

    def snapshots(self) -> dict[str, Any]:
        return self._get("/snapshots")

    def snapshot(self, height: int | None = None) -> dict[str, Any]:
        return self._get("/snapshot", {"height": str(height)} if height is not None else None)

    def index_txs(
        self,
        address: str | None = None,
        tx_type: str | None = None,
        limit: int = 50,
        offset: int = 0,
    ) -> dict[str, Any]:
        params = {"limit": str(limit), "offset": str(offset)}
        if address:
            params["address"] = address
        if tx_type:
            params["type"] = tx_type
        return self._get("/indexer/txs", params)

    def index_attestations(
        self,
        service_id: str | None = None,
        artifact_digest: str | None = None,
        auditor: str | None = None,
        status: str | None = None,
    ) -> dict[str, Any]:
        params = {
            "service_id": service_id or "",
            "artifact_digest": artifact_digest or "",
            "auditor": auditor or "",
            "status": status or "",
        }
        return self._get("/indexer/attestations", params)

    def index_proposals(
        self,
        status: str | None = None,
        action: str | None = None,
        proposer: str | None = None,
    ) -> dict[str, Any]:
        params = {
            "status": status or "",
            "action": action or "",
            "proposer": proposer or "",
        }
        return self._get("/indexer/proposals", params)

    def readiness(self) -> dict[str, Any]:
        """Aggregate live chain health, governance, registry, and cryptographic verification into a readiness report."""
        st = self.status()
        pr = self.params()
        cons = self.consensus()
        sig = self.signers()
        svcs = self.services().get("services", [])
        rels = self.releases().get("releases", [])
        atts = self.attestations().get("attestations", [])
        ver = self.verify()

        active_services = [s for s in svcs if s.get("status") == "active"]
        active_releases = [r for r in rels if r.get("status") == "active"]
        finalized_atts = [a for a in atts if a.get("status") == "finalized"]
        appealed_atts = [a for a in atts if a.get("status") == "appealed"]

        ready = bool(
            ver.get("valid")
            and not pr.get("paused", False)
            and cons.get("total_voting_power", 0) > 0
        )
        return {
            "ready": ready,
            "chain_id": st.get("chain_id"),
            "height": st.get("height"),
            "state_root": st.get("state_root"),
            "chain_verified": bool(ver.get("valid")),
            "paused": bool(pr.get("paused", False)),
            "quorum_voting_power": cons.get("quorum_voting_power"),
            "total_voting_power": cons.get("total_voting_power"),
            "signer_epoch": sig.get("signer_epoch", 0),
            "active_services": len(active_services),
            "active_releases": len(active_releases),
            "finalized_attestations": len(finalized_atts),
            "open_appeals": len(appealed_atts),
            "treasury_balance": pr.get("treasury_balance", 0),
        }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="python3 -m assurancectl.chain_rpc",
        description="Query a live 0aid appchain node over HTTP JSON-RPC.",
    )
    parser.add_argument("--rpc", default="http://127.0.0.1:26657", help="Live 0aid RPC base URL")
    parser.add_argument("--timeout", type=float, default=10.0, help="HTTP request timeout in seconds")
    parser.add_argument("--service-id", default=None, help="Optional service_id filter")
    parser.add_argument("--address", default=None, help="Optional address filter for index-txs")
    parser.add_argument("--tx-type", default=None, help="Optional tx type filter for index-txs")
    parser.add_argument("--digest", default=None, help="Optional artifact_digest filter for index-attestations")
    parser.add_argument("--auditor", default=None, help="Optional auditor address filter for index-attestations")
    parser.add_argument("--status", default=None, help="Optional status filter for index-attestations/index-proposals")
    parser.add_argument("--action", default=None, help="Optional action type filter for index-proposals")
    parser.add_argument("--proposer", default=None, help="Optional proposer address filter for index-proposals")
    parser.add_argument("--height", type=int, default=None, help="Optional snapshot height")
    parser.add_argument(
        "command",
        choices=[
            "health",
            "status",
            "params",
            "consensus",
            "validators",
            "proposals",
            "signers",
            "services",
            "releases",
            "attestations",
            "verify",
            "readiness",
            "metrics",
            "snapshots",
            "snapshot",
            "index-txs",
            "index-attestations",
            "index-proposals",
        ],
    )
    args = parser.parse_args(argv)
    try:
        client = ChainRPCClient(args.rpc, timeout=args.timeout)
        if args.command == "metrics":
            print(client.metrics(), end="")
            return 0
        if args.command == "services":
            out = client.services(args.service_id)
        elif args.command == "releases":
            out = client.releases(args.service_id)
        elif args.command == "snapshot":
            out = client.snapshot(args.height)
        elif args.command == "index-txs":
            out = client.index_txs(address=args.address, tx_type=args.tx_type)
        elif args.command == "index-attestations":
            out = client.index_attestations(
                service_id=args.service_id,
                artifact_digest=args.digest,
                auditor=args.auditor,
                status=args.status,
            )
        elif args.command == "index-proposals":
            out = client.index_proposals(status=args.status, action=args.action, proposer=args.proposer)
        else:
            out = getattr(client, args.command)()
    except (ChainRPCError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(out, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
