#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"

MODE="${1:-check}"
case "$MODE" in
  check|test|race|audit) ;;
  *) echo "usage: $0 {check|test|race|audit}" >&2; exit 2 ;;
esac

export GOFLAGS="-mod=readonly"
export GOTOOLCHAIN=auto
export GOENV=off
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

fail() {
  echo "error: $*" >&2
  exit 1
}

require_go() {
  command -v go >/dev/null 2>&1 || fail "Go is required"
  local found
  found="$(go version | awk '{print $3}')"
  [[ "$found" == "go$GO_VERSION" ]] || fail "Go $GO_VERSION is required; found $found"
}

require_module() {
  [[ -f go.mod ]] || fail "go.mod is missing; initialize the Go module before running Go checks"
}

require_python() {
  if [[ -n "${PYTHON:-}" ]]; then
    PY="$PYTHON"
  elif command -v python3 >/dev/null 2>&1; then
    PY="$(command -v python3)"
  elif command -v python >/dev/null 2>&1; then
    PY="$(command -v python)"
  else
    fail "Python 3.11+ is required for static audit"
  fi
}

case "$MODE" in
  check)
    require_go
    require_module
    GO_FILES=()
    while IFS= read -r -d '' file; do
      GO_FILES+=("$file")
    done < <(find . -path './.tools' -prune -o -path './.git' -prune -o -path './bin' -prune -o -type f -name '*.go' -print0)
    if [[ ${#GO_FILES[@]} -gt 0 ]]; then
      UNFORMATTED="$(gofmt -l "${GO_FILES[@]}")"
      [[ -z "$UNFORMATTED" ]] || fail "gofmt required for:\n$UNFORMATTED"
    fi
    echo "[check] go build ./..."
    go build ./...
    echo "[check] go vet ./..."
    go vet ./...
    ;;
  test)
    require_go
    require_module
    echo "[test] go test ./... -count=1"
    go test ./... -count=1
    ;;
  race)
    require_go
    require_module
    echo "[race] go test -race ./... -count=1"
    go test -race ./... -count=1
    ;;
  audit)
    require_python
    echo "[audit] static workflow/config audit"
    "$PY" scripts/audit_static.py
    require_go
    require_module
    echo "[audit] go mod tidy -diff"
    go mod tidy -diff
    echo "[audit] go mod verify"
    go mod verify
    echo "[audit] qaqctl contract audit"
    go run ./cmd/qaqctl contract audit --root "$ROOT"
    GOVULNCHECK="$ROOT/.tools/bin/govulncheck"
    if [[ "${OS:-}" == "Windows_NT" ]]; then
      GOVULNCHECK="$GOVULNCHECK.exe"
    fi
    [[ -x "$GOVULNCHECK" ]] || fail "govulncheck is missing; run make tools"
    echo "[audit] govulncheck ./..."
    "$GOVULNCHECK" ./...
    ;;
esac

echo "[$MODE] ok"
