#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

CHECK=0
case "${1:-}" in
  "") ;;
  --check) CHECK=1 ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac

if ! find api/proto -type f -name '*.proto' -print -quit 2>/dev/null | grep -q .; then
  echo "[generate] scaffold skip: no .proto files under api/proto"
  exit 0
fi

BUF_INPUT=""
if [[ -f buf.yaml && -f buf.gen.yaml ]]; then
  BUF_INPUT="."
elif [[ -f api/proto/buf.yaml && -f api/proto/buf.gen.yaml ]]; then
  BUF_INPUT="api/proto"
else
  echo "error: root or api/proto buf.yaml and buf.gen.yaml are required before generation" >&2
  exit 1
fi

BUF="$ROOT/.tools/bin/buf"
if [[ "${OS:-}" == "Windows_NT" ]]; then
  BUF="$BUF.exe"
fi
if [[ ! -x "$BUF" ]]; then
  echo "error: buf is not installed; run scripts/bootstrap-tools.sh or make tools" >&2
  exit 1
fi
export PATH="$ROOT/.tools/bin:$PATH"

hash_generated() {
  if [[ -d api/gen/go ]]; then
    find api/gen/go -type f -print0 | sort -z | xargs -0 sha256sum
  fi
}

BEFORE=""
if [[ "$CHECK" -eq 1 ]]; then
  BEFORE="$(hash_generated)"
fi

if [[ "$BUF_INPUT" == "." ]]; then
  "$BUF" lint
  "$BUF" generate
else
  "$BUF" lint "$BUF_INPUT"
  "$BUF" generate "$BUF_INPUT"
fi

if [[ "$CHECK" -eq 1 ]]; then
  AFTER="$(hash_generated)"
  if [[ "$BEFORE" != "$AFTER" ]]; then
    echo "error: generated files differ from the checked-in contract outputs; run generate and review changes" >&2
    exit 1
  fi
fi

echo "[generate] ok"
