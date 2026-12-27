"""Unit tests for the pure-stdlib assurancectl.chain_rpc live 0aid RPC bridge."""

from __future__ import annotations

import io
import json
import threading
import unittest
from contextlib import redirect_stderr, redirect_stdout
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlparse

from assurancectl.chain_rpc import ChainRPCClient, ChainRPCError, main


class _MockZeroAIDHandler(BaseHTTPRequestHandler):
    def log_message(self, format: str, *args: object) -> None:  # noqa: A002
        return

    def _send(self, code: int, payload: dict) -> None:
        raw = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        qs = parse_qs(parsed.query)
        routes = {
            "/health": {"ok": True, "chain_id": "0ai-assurance-1", "height": 5},
            "/status": {"chain_id": "0ai-assurance-1", "height": 5, "state_root": "abc123"},
            "/params": {"paused": False, "proposal_bond": 10000000, "treasury_balance": 99000000000},
            "/consensus": {"total_voting_power": 100, "quorum_voting_power": 67},
            "/validators": {"validators": [{"id": "val-1", "voting_power": 20}]},
            "/gov/proposals": {"proposals": [{"id": 1, "status": "passed", "executed": True}]},
            "/gov/signers": {"signer_epoch": 1, "active_signers": ["signer-a", "signer-b"]},
            "/attestations": {"attestations": [{"id": "att-1", "status": "finalized", "verdict": "pass"}]},
            "/verify": {"valid": True, "blocks_verified": 6, "transactions_total": 5},
            "/snapshots": {"snapshots": [{"height": 5, "snapshot_hash": "snap5"}]},
            "/snapshot": {"height": 5, "snapshot_hash": "snap5", "chain_id": "0ai-assurance-1"},
            "/indexer/txs": {"total": 1, "txs": [{"tx_hash": "tx1", "type": "transfer"}]},
            "/indexer/attestations": {"total": 1, "attestations": [{"id": "att-1", "status": "finalized"}]},
            "/indexer/proposals": {"total": 1, "proposals": [{"id": 1, "status": "passed"}]},
        }
        if parsed.path == "/metrics":
            raw = b"# HELP zeroai_chain_height Height\n# TYPE zeroai_chain_height gauge\nzeroai_chain_height 5\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            return
        if parsed.path in routes:
            self._send(200, routes[parsed.path])
            return
        if parsed.path == "/registry/services":
            if "id" in qs:
                if qs["id"][0] == "svc-1":
                    self._send(200, {"service_id": "svc-1", "status": "active"})
                else:
                    self._send(404, {"error": "not found"})
                return
            self._send(200, {"services": [{"service_id": "svc-1", "status": "active"}]})
            return
        if parsed.path == "/registry/releases":
            self._send(200, {"releases": [{"key": "svc-1@v1.0.0", "service_id": "svc-1", "status": "active"}]})
            return
        self._send(404, {"error": "unknown route"})


class ChainRPCTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.server = HTTPServer(("127.0.0.1", 0), _MockZeroAIDHandler)
        cls.port = cls.server.server_address[1]
        cls.base_url = f"http://127.0.0.1:{cls.port}"
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls) -> None:
        cls.server.shutdown()
        cls.server.server_close()

    def test_client_endpoints_and_readiness(self) -> None:
        client = ChainRPCClient(self.base_url)
        self.assertTrue(client.health()["ok"])
        self.assertEqual(client.status()["height"], 5)
        self.assertFalse(client.params()["paused"])
        self.assertEqual(client.signers()["signer_epoch"], 1)
        self.assertEqual(client.services("svc-1")["service_id"], "svc-1")
        self.assertEqual(len(client.releases("svc-1")["releases"]), 1)
        self.assertTrue(client.verify()["valid"])

        report = client.readiness()
        self.assertTrue(report["ready"])
        self.assertTrue(report["chain_verified"])
        self.assertEqual(report["signer_epoch"], 1)
        self.assertEqual(report["active_services"], 1)
        self.assertEqual(report["active_releases"], 1)
        self.assertEqual(report["finalized_attestations"], 1)

    def test_client_errors(self) -> None:
        with self.assertRaises(ValueError):
            ChainRPCClient("ftp://invalid")
        client = ChainRPCClient(self.base_url)
        with self.assertRaises(ChainRPCError) as ctx:
            client.services("missing-svc")
        self.assertEqual(ctx.exception.status_code, 404)

    def test_cli_readiness_and_error_exit(self) -> None:
        out = io.StringIO()
        with redirect_stdout(out):
            rc = main(["--rpc", self.base_url, "readiness"])
        self.assertEqual(rc, 0)
        parsed = json.loads(out.getvalue())
        self.assertTrue(parsed["ready"])

        err = io.StringIO()
        with redirect_stderr(err):
            rc_err = main(["--rpc", self.base_url, "--service-id", "missing", "services"])
        self.assertEqual(rc_err, 1)
        self.assertIn("404", err.getvalue())

    def test_metrics_snapshots_and_indexer(self) -> None:
        client = ChainRPCClient(self.base_url)
        self.assertIn("zeroai_chain_height 5", client.metrics())
        self.assertEqual(len(client.snapshots()["snapshots"]), 1)
        self.assertEqual(client.snapshot(5)["height"], 5)
        self.assertEqual(client.index_txs(tx_type="transfer")["total"], 1)
        self.assertEqual(client.index_attestations(status="finalized")["total"], 1)
        self.assertEqual(client.index_proposals(status="passed")["total"], 1)

        out = io.StringIO()
        with redirect_stdout(out):
            self.assertEqual(main(["--rpc", self.base_url, "metrics"]), 0)
        self.assertIn("zeroai_chain_height 5", out.getvalue())


if __name__ == "__main__":
    unittest.main()
