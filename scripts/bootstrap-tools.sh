#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"

FORCE=0
if [[ "${1:-}" == "--force" ]]; then
  FORCE=1
elif [[ -n "${1:-}" ]]; then
  echo "usage: $0 [--force]" >&2
  exit 2
fi

if ! command -v go >/dev/null 2>&1; then
  echo "error: Go is required" >&2
  exit 1
fi

GO_VERSION_TEXT="$(go version | awk '{print $3}')"
if [[ "$GO_VERSION_TEXT" != "go$GO_VERSION" ]]; then
  echo "error: Go $GO_VERSION is required; found $GO_VERSION_TEXT" >&2
  exit 1
fi

TOOL_ROOT="$ROOT/.tools"
BIN_DIR="$TOOL_ROOT/bin"
LOCK_FILE="$TOOL_ROOT/tools.lock"
mkdir -p "$BIN_DIR" "$TOOL_ROOT/gomodcache" "$TOOL_ROOT/gocache" "$TOOL_ROOT/tmp" "$TOOL_ROOT/gopath"

export GOBIN="$BIN_DIR"
export GOMODCACHE="$TOOL_ROOT/gomodcache"
export GOCACHE="$TOOL_ROOT/gocache"
export GOTMPDIR="$TOOL_ROOT/tmp"
export GOPATH="$TOOL_ROOT/gopath"
export GOTOOLCHAIN=auto
export GOENV=off
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

native_path() {
  if command -v cygpath >/dev/null 2>&1; then
    cygpath -w "$1"
  else
    printf '%s' "$1"
  fi
}

SUFFIX=""
if [[ "${OS:-}" == "Windows_NT" ]]; then
  SUFFIX=".exe"
  export GOBIN="$(native_path "$BIN_DIR")"
  export GOMODCACHE="$(native_path "$TOOL_ROOT/gomodcache")"
  export GOCACHE="$(native_path "$TOOL_ROOT/gocache")"
  export GOTMPDIR="$(native_path "$TOOL_ROOT/tmp")"
  export GOPATH="$(native_path "$TOOL_ROOT/gopath")"
fi

TOOL_NAMES=(buf protoc-gen-go protoc-gen-go-grpc govulncheck)
TOOL_MODULES=(
  "github.com/bufbuild/buf/cmd/buf"
  "google.golang.org/protobuf/cmd/protoc-gen-go"
  "google.golang.org/grpc/cmd/protoc-gen-go-grpc"
  "golang.org/x/vuln/cmd/govulncheck"
)
TOOL_VERSIONS=(
  "$BUF_VERSION"
  "$PROTOC_GEN_GO_VERSION"
  "$PROTOC_GEN_GO_GRPC_VERSION"
  "$GOVULNCHECK_VERSION"
)

PREVIOUS_LOCK=""
if [[ -f "$LOCK_FILE" ]]; then
  PREVIOUS_LOCK="$(<"$LOCK_FILE")"
fi
: > "$LOCK_FILE"
for i in "${!TOOL_NAMES[@]}"; do
  name="${TOOL_NAMES[$i]}"
  module="${TOOL_MODULES[$i]}"
  version="${TOOL_VERSIONS[$i]}"
  exe="$BIN_DIR/$name$SUFFIX"
  locked="$(printf '%s\n' "$PREVIOUS_LOCK" | sed -n "s/^$name=//p")"

  if [[ -f "$exe" && "$FORCE" -eq 0 && "$locked" == "$version" ]]; then
    echo "[tools] $name $version already installed"
  else
    echo "[tools] installing $name $version into $BIN_DIR"
    go install "$module@$version"
    if [[ ! -f "$exe" ]]; then
      echo "error: expected tool binary was not created: $exe" >&2
      exit 1
    fi
  fi
  printf '%s=%s\n' "$name" "$version" >> "$LOCK_FILE"
done

echo "[tools] ready: $BIN_DIR"
echo "[tools] no global binaries were installed"
