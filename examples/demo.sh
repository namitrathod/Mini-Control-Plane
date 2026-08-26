#!/usr/bin/env bash
set -euo pipefail
BASE="${BASE:-http://127.0.0.1:8080}"

echo "== catalog =="
curl -sS "$BASE/v1/catalog" | head -c 400
echo

echo "== agent: generate spec from Redis Dockerfile =="
CONTENT=$(python - <<'PY'
from pathlib import Path
import json
print(json.dumps(Path("examples/redis/Dockerfile").read_text()))
PY
)
curl -sS -X POST "$BASE/v1/agent/generate" \
  -H 'Content-Type: application/json' \
  -d "{\"source\":\"dockerfile\",\"content\":$CONTENT}"
echo

echo "== provision redis tenant =="
TENANT=$(curl -sS -X POST "$BASE/v1/tenants" \
  -H 'Content-Type: application/json' \
  -d '{"name":"acme","service":"redis","replicas":1}')
echo "$TENANT"
ID=$(python - <<PY
import json,sys
print(json.loads('''$TENANT''')["id"])
PY
)

echo "== scale to 2 =="
curl -sS -X POST "$BASE/v1/tenants/$ID/scale" -H 'Content-Type: application/json' -d '{"replicas":2}'
echo

echo "== stop / start =="
curl -sS -X POST "$BASE/v1/tenants/$ID/stop"
echo
curl -sS -X POST "$BASE/v1/tenants/$ID/start"
echo

echo "== delete =="
curl -sS -X DELETE "$BASE/v1/tenants/$ID"
echo
