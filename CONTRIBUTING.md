# Contributing

External contributions are not automatically accepted.

By submitting a patch, proposal, design, or issue contribution to this
repository, you confirm that:

- you have the right to submit the material
- the submission does not violate third-party rights
- you understand the project is owner-controlled and may reject, rewrite, or
  decline to merge your submission

No contribution changes ownership of the project. Accepted submissions may be
integrated under the repository's governing license and control model.

Security-sensitive matters should not be opened as public issues. Use
`SECURITY.md` instead.

## Developer Guide

### Prerequisites

- Go (the version declared in `go.mod`, currently 1.25 or newer)
- Python 3.10, 3.11, 3.12, or 3.13 (the package requires Python >= 3.10)
- Optional: [`ruff`](https://docs.astral.sh/ruff/) for Python linting,
  [`actionlint`](https://github.com/rhysd/actionlint) for workflow linting,
  [`coverage`](https://coverage.readthedocs.io/) for Python coverage, and
  `pytest` as an alternative test runner

The Python package has no runtime dependencies. To install the development
tools into a virtual environment:

```bash
python3 -m venv .venv
. .venv/bin/activate
python -m pip install -e . ruff coverage pytest
```

### Running tests locally

Go:

```bash
go build ./...
go vet ./...
go test -race -cover ./...
```

Python (standard library `unittest`):

```bash
PYTHONPATH=src python3 -m unittest discover -s tests
```

Python (`pytest`, optional alternative runner):

```bash
PYTHONPATH=.:src python3 -m pytest
```

Bare `pytest` needs the `pythonpath`/`testpaths` settings that the Wave 1
change to `pyproject.toml` adds; until then, set `PYTHONPATH` as shown so
tests that import `scripts.*` can be collected.

Coverage:

```bash
go test -race -coverprofile=go-coverage.out ./...
go tool cover -func=go-coverage.out

PYTHONPATH=src python3 -m coverage run --source=src -m unittest discover -s tests
python3 -m coverage report -m
```

The `Coverage` workflow (`.github/workflows/coverage.yml`) runs the same
coverage commands on pull requests and uploads `go-coverage.out` and
`coverage.xml` as artifacts.

### Linting and formatting

```bash
ruff check .
gofmt -l .        # prints nothing when every Go file is formatted
gofmt -w .        # reformat Go files in place
actionlint        # lint .github/workflows/*.yml
```

### CLI error handling and exit codes

`assurancectl` (`python -m assurancectl.cli`) and `0aid` report bad input
without Python or Go stack traces:

- **Exit 0**: the command completed successfully.
- **Exit 1**: invalid or missing input. The CLI prints a single concise line to
  `stderr` and exits. `assurancectl` turns validation failures, malformed
  JSON, non-UTF-8 input, and missing or unreadable files into messages such as
  `error: invalid JSON: ... (line L, column C)`,
  `error: input is not valid UTF-8: ...`, or `error: No such file or directory: <path>`.
  `0aid` prints the error to `stderr` and exits 1.
- **Exit 2**: `assurancectl` also uses exit code 2 for completed governance
  checks whose outcome needs attention (for example a `not_ready` readiness
  report, a `hold` disposition, drift that should `escalate`, invalid replay
  events, or a threat scan that blocks execution), and `argparse` exits 2 on
  usage errors.

### GitHub connector HTTP behavior

The GitHub connector (`src/mcp_connectors/github.py`) applies these transport
rules to every request:

- **30 second timeout**: every request uses a 30s timeout
  (`DEFAULT_TIMEOUT_SECONDS = 30.0`), so a stalled connection cannot hang the
  caller indefinitely.
- **Cross-host redirect `Authorization` stripping**: when a redirect changes
  the scheme, host, or port, the `Authorization` header is removed from the
  redirected request so the token is never forwarded to another origin.
- **HTTPS to HTTP downgrade refusal**: redirects from an HTTPS URL to a
  non-HTTPS URL are refused.
- **Percent-encoded URL segments**: owner, repository, and other path values
  are percent-encoded (`urllib.parse.quote(..., safe="")`) before they are
  placed in request URLs.
- Network failures, timeouts, and HTTP error statuses are surfaced as
  `GitHubAPIError` rather than raw `urllib` exceptions.

### Signer rotation and audit ledger integrity

Signer rotation verification receipts are signed with HMAC-SHA256
(`0ai-hmac-sha256-v1`). The activation audit ledger paths re-verify those
signatures instead of trusting that a signature value is merely present:

- `SignerRotationActivationAuditAppend` recomputes the digest of
  `AppliedPolicy` and requires it to equal `AppliedPolicyDigest`, and requires
  the verification receipt's `policy_digest` to match. It then recomputes the
  verification-receipt HMAC with the incoming signer's shared secret from the
  applied policy and compares it with `hmac.Equal` (constant time).
- The signature envelope is checked as well: the signer must exist in the
  applied policy, `key_id` and `actor_id` must match that signer, the shared
  secret must be non-blank, and `format`, `signed_at`, and `expires_at` must
  match the values `SignerRotationVerify` derives.
- Ledger reconcile, export, and export verification re-verify stored entries
  the same way and report forged, truncated, or modified signatures, entries
  signed with the wrong key, and policy digest mismatches as issues instead of
  treating the ledger as consistent.
