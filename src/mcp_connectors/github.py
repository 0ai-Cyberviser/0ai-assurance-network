"""GitHub MCP connector — REST and GraphQL helpers for pull-request operations.

Provides:
- :class:`GitHubAPIError` — raised on non-2xx REST responses.
- :class:`GitHubGraphQLError` — raised when a GraphQL response contains errors.
- :func:`_github_request` — low-level REST helper (patchable in tests).
- :func:`_graphql_request` — low-level GraphQL helper (patchable in tests).
- :func:`_is_node_id` — distinguish GraphQL node IDs from numeric database IDs.
- :class:`GitHubMCPConnector` — high-level connector class.

No third-party dependencies — uses only stdlib ``urllib`` and ``json``.
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any


# ---------------------------------------------------------------------------
# Exceptions
# ---------------------------------------------------------------------------


class GitHubAPIError(Exception):
    """Raised when the GitHub REST API returns a non-2xx status code."""

    def __init__(self, status_code: int, message: str) -> None:
        super().__init__(message)
        self.status_code = status_code


class GitHubGraphQLError(Exception):
    """Raised when a GitHub GraphQL response contains one or more errors."""

    def __init__(self, errors: list[dict]) -> None:
        messages = "; ".join(e.get("message", "") for e in errors)
        super().__init__(messages)
        self.errors = errors


# ---------------------------------------------------------------------------
# HTTP transport hardening
# ---------------------------------------------------------------------------

#: Default timeout (seconds) applied to every GitHub HTTP request so a stalled
#: connection cannot hang the caller indefinitely.
DEFAULT_TIMEOUT_SECONDS = 30.0

def _origin(url: str) -> tuple[str, str, int | None]:
    parts = urllib.parse.urlsplit(url)
    scheme = parts.scheme.lower()
    port = parts.port
    if port is None:
        port = {"https": 443, "http": 80}.get(scheme)
    return scheme, (parts.hostname or "").lower(), port


class _SafeRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Redirect handler that never forwards credentials to a different origin.

    ``urllib`` copies request headers, including ``Authorization``, onto the
    redirected request even when the redirect points at another host.  This
    handler strips ``Authorization`` whenever the scheme, host, or port
    changes, and refuses redirects that downgrade from HTTPS to HTTP.
    """

    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[override]
        new_req = super().redirect_request(req, fp, code, msg, headers, newurl)
        if new_req is None:
            return None
        old_origin = _origin(req.full_url)
        new_origin = _origin(new_req.full_url)
        if old_origin[0] == "https" and new_origin[0] != "https":
            raise urllib.error.HTTPError(
                req.full_url,
                code,
                "refusing redirect from HTTPS to a non-HTTPS URL",
                headers,
                fp,
            )
        if new_origin != old_origin:
            new_req.remove_header("Authorization")
        return new_req


_OPENER = urllib.request.build_opener(_SafeRedirectHandler())


_DEFAULT_URLOPEN = urllib.request.urlopen


def _urlopen(req: urllib.request.Request, *, timeout: float = DEFAULT_TIMEOUT_SECONDS):
    """Open *req* with a timeout and credential-safe redirect handling.

    If ``urllib.request.urlopen`` has been replaced (as existing tests do with
    ``unittest.mock.patch``), the replacement is called instead so those tests
    keep working unchanged.
    """
    if urllib.request.urlopen is not _DEFAULT_URLOPEN:
        return urllib.request.urlopen(req)
    return _OPENER.open(req, timeout=timeout)


def _quote_segment(value: Any, name: str) -> str:
    """Percent-encode a single URL path segment supplied by the caller.

    Rejects empty values and the dot segments ``.``/``..`` so caller-supplied
    owner, repo, or identifier values cannot change the request path or add
    query/fragment components.
    """
    text = str(value)
    if text == "" or text in {".", ".."}:
        raise ValueError(f"invalid GitHub {name}: {text!r}")
    return urllib.parse.quote(text, safe="")


def _network_error(exc: BaseException) -> GitHubAPIError:
    reason = getattr(exc, "reason", exc)
    return GitHubAPIError(0, f"GitHub request failed: {reason}")


# ---------------------------------------------------------------------------
# Module-level helpers (patchable at mcp_connectors.github._github_request
# and mcp_connectors.github._graphql_request)
# ---------------------------------------------------------------------------

_GITHUB_API_BASE = "https://api.github.com"
_GRAPHQL_URL = "https://api.github.com/graphql"


def _github_request(
    method: str,
    url: str,
    *,
    token: str,
    json_data: Any = None,
) -> dict:
    """Make a REST API call to GitHub.

    Parameters
    ----------
    method:
        HTTP verb (e.g. ``"GET"``, ``"POST"``).
    url:
        Full URL to request.
    token:
        GitHub personal access token (used in ``Authorization`` header).
    json_data:
        Optional request body; serialised to JSON and sent with
        ``Content-Type: application/json``.

    Returns
    -------
    dict
        Parsed JSON response body.

    Raises
    ------
    GitHubAPIError
        If the response status code is not in the 2xx range.
    """
    body: bytes | None = None
    if json_data is not None:
        body = json.dumps(json_data).encode()

    req = urllib.request.Request(
        url,
        data=body,
        method=method,
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "Content-Type": "application/json",
        },
    )
    try:
        with _urlopen(req) as resp:
            return json.loads(resp.read().decode())
    except urllib.error.HTTPError as exc:
        try:
            payload = json.loads(exc.read().decode())
            message = payload.get("message", str(exc))
        except Exception:
            message = str(exc)
        raise GitHubAPIError(exc.code, message) from exc
    except (urllib.error.URLError, TimeoutError, ConnectionError) as exc:
        raise _network_error(exc) from exc


def _graphql_request(query: str, variables: dict, *, token: str) -> dict:
    """Make a GraphQL request to GitHub.

    Parameters
    ----------
    query:
        GraphQL query or mutation string.
    variables:
        Variables dict for the query.
    token:
        GitHub personal access token.

    Returns
    -------
    dict
        The ``data`` field of the GraphQL response.

    Raises
    ------
    GitHubGraphQLError
        If the response JSON contains a top-level ``errors`` key.
    """
    payload = json.dumps({"query": query, "variables": variables}).encode()
    req = urllib.request.Request(
        _GRAPHQL_URL,
        data=payload,
        method="POST",
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
        },
    )
    try:
        with _urlopen(req) as resp:
            result = json.loads(resp.read().decode())
    except urllib.error.HTTPError as exc:
        raise GitHubAPIError(exc.code, str(exc)) from exc
    except (urllib.error.URLError, TimeoutError, ConnectionError) as exc:
        raise _network_error(exc) from exc

    if "errors" in result:
        raise GitHubGraphQLError(result["errors"])

    return result.get("data", {})


# ---------------------------------------------------------------------------
# Helper
# ---------------------------------------------------------------------------


def _is_node_id(value: str) -> bool:
    """Return True if *value* looks like a GraphQL node ID.

    A node ID is a non-empty string that is **not** purely numeric (numeric
    strings are treated as REST database IDs).
    """
    return bool(value) and not value.isdigit()


# ---------------------------------------------------------------------------
# Main connector class
# ---------------------------------------------------------------------------


class GitHubMCPConnector:
    """High-level connector for GitHub pull-request operations."""

    def __init__(self, token: str) -> None:
        self._token = token

    # ------------------------------------------------------------------
    # Reviews
    # ------------------------------------------------------------------

    def add_review_to_pr(
        self,
        owner: str,
        repo: str,
        pull_number: int,
        body: str = "",
        event: str = "COMMENT",
    ) -> dict:
        """Submit a review on a pull request.

        POST /repos/{owner}/{repo}/pulls/{pull_number}/reviews

        Parameters
        ----------
        owner:
            Repository owner (user or organisation login).
        repo:
            Repository name.
        pull_number:
            Pull request number.
        body:
            Optional review comment body text.
        event:
            Review event type — ``"COMMENT"``, ``"APPROVE"``, or
            ``"REQUEST_CHANGES"``.

        Returns
        -------
        dict
            A normalised response with keys:

            - ``review_id`` — integer database ID
            - ``review_node_id`` — GraphQL node ID string
            - ``state`` — review state string
            - ``user`` — login string of the reviewer
            - ``body`` — review body
            - ``submitted_at`` — ISO 8601 timestamp string
        """
        url = (
            f"{_GITHUB_API_BASE}/repos/{_quote_segment(owner, 'owner')}"
            f"/{_quote_segment(repo, 'repo')}"
            f"/pulls/{_quote_segment(pull_number, 'pull_number')}/reviews"
        )
        payload: dict[str, Any] = {}
        if body:
            payload["body"] = body
        if event:
            payload["event"] = event
        raw = _github_request("POST", url, token=self._token, json_data=payload)
        return {
            "review_id": raw["id"],
            "review_node_id": raw["node_id"],
            "state": raw["state"],
            "user": raw["user"]["login"],
            "body": raw.get("body", ""),
            "submitted_at": raw.get("submitted_at"),
        }

    def dismiss_pull_request_review(
        self,
        owner: str,
        repo: str,
        pull_number: int,
        review_id: Any,
        message: str = "",
    ) -> dict:
        """Dismiss a pull-request review using the GraphQL API.

        If *review_id* is a numeric (database) ID the method first resolves
        the GraphQL node ID via a REST GET call, then calls the GraphQL
        ``dismissPullRequestReview`` mutation.  If *review_id* is already a
        node ID it is used directly.

        Parameters
        ----------
        owner:
            Repository owner.
        repo:
            Repository name.
        pull_number:
            Pull request number.
        review_id:
            Either a numeric database ID (``int`` or numeric ``str``) or a
            GraphQL node ID string.
        message:
            Dismissal message (required by the GitHub GraphQL API).

        Returns
        -------
        dict
            A dict with at least the key ``state``.
        """
        node_id: str
        if _is_node_id(str(review_id)):
            node_id = str(review_id)
        else:
            url = (
                f"{_GITHUB_API_BASE}/repos/{_quote_segment(owner, 'owner')}"
                f"/{_quote_segment(repo, 'repo')}"
                f"/pulls/{_quote_segment(pull_number, 'pull_number')}"
                f"/reviews/{_quote_segment(review_id, 'review_id')}"
            )
            raw = _github_request("GET", url, token=self._token)
            node_id = raw["node_id"]

        mutation = """
        mutation DismissReview($reviewId: ID!, $message: String!) {
          dismissPullRequestReview(input: {pullRequestReviewId: $reviewId, message: $message}) {
            pullRequestReview {
              id
              state
            }
          }
        }
        """
        variables = {"reviewId": node_id, "message": message}
        data = _graphql_request(mutation, variables, token=self._token)
        review = data["dismissPullRequestReview"]["pullRequestReview"]
        return {"state": review["state"], "id": review.get("id", node_id)}
