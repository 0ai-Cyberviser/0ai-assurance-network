"""Hardening tests for the GitHub HTTP transport used by the MCP connectors.

Covers:
- request timeouts are applied to every outbound call
- ``Authorization`` is not forwarded across origins on redirects
- HTTPS -> HTTP redirect downgrades are refused
- network failures surface as ``GitHubAPIError`` instead of raw urllib errors
- caller-supplied owner/repo/identifier path segments are percent-encoded
"""

from __future__ import annotations

import json
import sys
import threading
import unittest
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import mcp_connectors.github as gh_mod
from github_mcp.pull_requests import update_pull_request
from mcp_connectors.github import (
    GitHubAPIError,
    GitHubMCPConnector,
    _quote_segment,
)


class _RecordingHandler(BaseHTTPRequestHandler):
    """Records requests and serves scripted responses keyed by path."""

    routes: dict = None
    log: list = None

    def do_GET(self) -> None:
        type(self).log.append({"path": self.path, "auth": self.headers.get("Authorization")})
        action = type(self).routes.get(self.path, ("json", {"path": self.path}))
        kind = action[0]
        if kind == "redirect":
            self.send_response(302)
            self.send_header("Location", action[1])
            self.end_headers()
            return
        if kind == "stall":
            threading.Event().wait(action[1])
        body = json.dumps(action[1]).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_POST = do_GET
    do_PATCH = do_GET

    def log_message(self, *args) -> None:  # silence test output
        pass


def _start_server(routes: dict):
    handler = type("Handler", (_RecordingHandler,), {"routes": routes, "log": []})
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    server.daemon_threads = True
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server, handler


class _ServerTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self._servers = []

    def tearDown(self) -> None:
        for server in self._servers:
            server.shutdown()
            server.server_close()

    def serve(self, routes: dict):
        server, handler = _start_server(routes)
        self._servers.append(server)
        return server, handler, f"http://127.0.0.1:{server.server_address[1]}"


class TestTimeouts(_ServerTestCase):
    def test_default_timeout_is_positive_and_bounded(self) -> None:
        self.assertGreater(gh_mod.DEFAULT_TIMEOUT_SECONDS, 0)
        self.assertLessEqual(gh_mod.DEFAULT_TIMEOUT_SECONDS, 120)

    def test_rest_request_passes_timeout_to_transport(self) -> None:
        captured = {}
        real_open = gh_mod._OPENER.open

        def spy(req, timeout=None):
            captured["timeout"] = timeout
            return real_open(req, timeout=timeout)

        _, _, base = self.serve({})
        with patch.object(gh_mod._OPENER, "open", side_effect=spy):
            gh_mod._github_request("GET", base + "/x", token="t")
        self.assertEqual(captured["timeout"], gh_mod.DEFAULT_TIMEOUT_SECONDS)

    def test_graphql_request_passes_timeout_to_transport(self) -> None:
        captured = {}
        real_open = gh_mod._OPENER.open

        def spy(req, timeout=None):
            captured["timeout"] = timeout
            return real_open(req, timeout=timeout)

        _, _, base = self.serve({})
        with patch.object(gh_mod, "_GRAPHQL_URL", base + "/graphql"), patch.object(
            gh_mod._OPENER, "open", side_effect=spy
        ):
            gh_mod._graphql_request("query { viewer { login } }", {}, token="t")
        self.assertEqual(captured["timeout"], gh_mod.DEFAULT_TIMEOUT_SECONDS)

    def test_update_pull_request_passes_timeout_to_transport(self) -> None:
        captured = {}
        real_open = gh_mod._OPENER.open

        def spy(req, timeout=None):
            captured["timeout"] = timeout
            # Send the PATCH to the local server instead of api.github.com.
            local = urllib.request.Request(
                base + "/patched", data=req.data, method="PATCH", headers=dict(req.header_items())
            )
            return real_open(local, timeout=timeout)

        _, _, base = self.serve({})
        pr = {"head": {"repo": {"id": 1}}, "base": {"repo": {"id": 1}}}
        with patch.object(gh_mod._OPENER, "open", side_effect=spy):
            result = update_pull_request("o", "r", 1, pr, {"title": "x"}, token="t")
        self.assertEqual(result, {"path": "/patched"})
        self.assertEqual(captured["timeout"], gh_mod.DEFAULT_TIMEOUT_SECONDS)

    def test_stalled_server_times_out_as_github_api_error(self) -> None:
        _, _, base = self.serve({"/slow": ("stall", 2.0)})
        with (
            patch.object(
                gh_mod,
                "_urlopen",
                side_effect=lambda req: gh_mod._OPENER.open(req, timeout=0.2),
            ),
            self.assertRaises(GitHubAPIError) as ctx,
        ):
            gh_mod._github_request("GET", base + "/slow", token="t")
        self.assertEqual(ctx.exception.status_code, 0)


class TestRedirectCredentialSafety(_ServerTestCase):
    def test_cross_host_redirect_strips_authorization(self) -> None:
        _, target_handler, target_base = self.serve({})
        target_host = target_base.replace("127.0.0.1", "localhost")
        _, _, base = self.serve({"/start": ("redirect", target_host + "/landed")})
        result = gh_mod._github_request("GET", base + "/start", token="SECRET")
        self.assertEqual(result, {"path": "/landed"})
        self.assertEqual(len(target_handler.log), 1)
        self.assertIsNone(target_handler.log[0]["auth"])

    def test_same_origin_redirect_keeps_authorization(self) -> None:
        _, handler, base = self.serve(
            {"/start": ("redirect", "/landed"), "/landed": ("json", {"ok": True})}
        )
        result = gh_mod._github_request("GET", base + "/start", token="SECRET")
        self.assertEqual(result, {"ok": True})
        self.assertEqual(handler.log[-1]["auth"], "Bearer SECRET")

    def test_https_to_http_redirect_is_refused(self) -> None:
        handler = gh_mod._SafeRedirectHandler()
        req = gh_mod.urllib.request.Request(
            "https://api.github.com/repos/o/r", headers={"Authorization": "Bearer SECRET"}
        )
        with self.assertRaises(urllib.error.HTTPError):
            handler.redirect_request(
                req, None, 302, "Found", {}, "http://api.github.com/repos/o/r"
            )

    def test_cross_origin_https_redirect_strips_authorization(self) -> None:
        handler = gh_mod._SafeRedirectHandler()
        req = gh_mod.urllib.request.Request(
            "https://api.github.com/repos/o/r", headers={"Authorization": "Bearer SECRET"}
        )
        new_req = handler.redirect_request(
            req, None, 302, "Found", {}, "https://evil.example/collect"
        )
        self.assertIsNotNone(new_req)
        self.assertIsNone(new_req.get_header("Authorization"))

    def test_same_origin_https_redirect_keeps_authorization(self) -> None:
        handler = gh_mod._SafeRedirectHandler()
        req = gh_mod.urllib.request.Request(
            "https://api.github.com/repos/o/r", headers={"Authorization": "Bearer SECRET"}
        )
        new_req = handler.redirect_request(
            req, None, 301, "Moved", {}, "https://api.github.com/repositories/1"
        )
        self.assertEqual(new_req.get_header("Authorization"), "Bearer SECRET")


class TestNetworkErrors(_ServerTestCase):
    def test_connection_refused_becomes_github_api_error(self) -> None:
        with self.assertRaises(GitHubAPIError) as ctx:
            gh_mod._github_request("GET", "http://127.0.0.1:9/x", token="t")
        self.assertEqual(ctx.exception.status_code, 0)
        self.assertIn("GitHub request failed", str(ctx.exception))

    def test_graphql_connection_refused_becomes_github_api_error(self) -> None:
        with (
            patch.object(gh_mod, "_GRAPHQL_URL", "http://127.0.0.1:9/graphql"),
            self.assertRaises(GitHubAPIError) as ctx,
        ):
                gh_mod._graphql_request("query { x }", {}, token="t")
        self.assertEqual(ctx.exception.status_code, 0)

    def test_update_pull_request_connection_refused_becomes_github_api_error(self) -> None:
        pr = {"head": {"repo": {"id": 1}}, "base": {"repo": {"id": 1}}}
        with (
            patch("github_mcp.pull_requests._urlopen", side_effect=urllib.error.URLError("down")),
            self.assertRaises(GitHubAPIError) as ctx,
        ):
                update_pull_request("o", "r", 1, pr, {"title": "x"}, token="t")
        self.assertEqual(ctx.exception.status_code, 0)


class TestPathSegmentEncoding(unittest.TestCase):
    def test_plain_segments_unchanged(self) -> None:
        self.assertEqual(_quote_segment("my-org", "owner"), "my-org")
        self.assertEqual(_quote_segment(42, "pull_number"), "42")

    def test_reserved_characters_are_encoded(self) -> None:
        self.assertEqual(_quote_segment("a/b", "repo"), "a%2Fb")
        self.assertEqual(_quote_segment("r?x=1", "repo"), "r%3Fx%3D1")
        self.assertEqual(_quote_segment("r#frag", "repo"), "r%23frag")
        self.assertEqual(_quote_segment("a b", "repo"), "a%20b")

    def test_empty_and_dot_segments_rejected(self) -> None:
        for bad in ("", ".", ".."):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                _quote_segment(bad, "owner")

    def _capture_url(self, target: str, call) -> str:
        captured = []

        def fake(req, *args, **kwargs):
            captured.append(req.full_url)
            raise urllib.error.URLError("stop")

        with patch(target, side_effect=fake), self.assertRaises(GitHubAPIError):
                call()
        return captured[0]

    def test_add_review_url_encodes_owner_and_repo(self) -> None:
        url = self._capture_url(
            "mcp_connectors.github._urlopen",
            lambda: GitHubMCPConnector("t").add_review_to_pr("o/../x", "r?y", 3, body="b"),
        )
        self.assertEqual(url, "https://api.github.com/repos/o%2F..%2Fx/r%3Fy/pulls/3/reviews")

    def test_update_pull_request_url_encodes_owner_and_repo(self) -> None:
        pr = {"head": {"repo": {"id": 1}}, "base": {"repo": {"id": 1}}}
        url = self._capture_url(
            "github_mcp.pull_requests._urlopen",
            lambda: update_pull_request("o/z", "r#f", 9, pr, {"title": "x"}, token="t"),
        )
        self.assertEqual(url, "https://api.github.com/repos/o%2Fz/r%23f/pulls/9")

    def test_normal_update_pull_request_url_unchanged(self) -> None:
        pr = {"head": {"repo": {"id": 1}}, "base": {"repo": {"id": 1}}}
        url = self._capture_url(
            "github_mcp.pull_requests._urlopen",
            lambda: update_pull_request("my-org", "my-repo", 42, pr, {"title": "x"}, token="t"),
        )
        self.assertEqual(url, "https://api.github.com/repos/my-org/my-repo/pulls/42")


if __name__ == "__main__":
    unittest.main()
