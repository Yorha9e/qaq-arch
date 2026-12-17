#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONFIG="${QAQ_CONFIG:-$ROOT/deploy/config.example.toml}"
if [[ -n "${QAQ_PYTHON:-}" ]]; then
  PYTHON="$QAQ_PYTHON"
elif command -v python3 >/dev/null 2>&1; then
  PYTHON="python3"
else
  PYTHON="python"
fi

"$PYTHON" - "$CONFIG" <<'PY'
import sys, time, tomllib, urllib.request
cfg=tomllib.load(open(sys.argv[1],'rb'))
checks={
  'qaqd': 'http://' + cfg['services']['qaqd']['admin_listen'] + '/healthz',
  'qaq-worker': 'http://' + cfg['services']['qaq_worker']['admin_listen'] + '/healthz',
  'qaq-index': 'http://' + cfg['services']['qaq_index']['admin_listen'] + '/healthz',
}
failed=[]
for name,url in checks.items():
    last_error=None
    for _ in range(50):
        try:
            with urllib.request.urlopen(url, timeout=2) as response:
                body=response.read().decode('utf-8')
                print(f'{name}: {response.status} {body.strip()}')
            break
        except Exception as exc:
            last_error=exc
            time.sleep(0.2)
    else:
        failed.append(f'{name}: {last_error}')
if failed:
    print('\n'.join(failed), file=sys.stderr)
    raise SystemExit(1)
PY
