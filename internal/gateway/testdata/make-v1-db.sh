#!/usr/bin/env bash
# Rebuilds testdata/v1.db: a database written by the gateway as it was
# before the rewrite (commit ed442ef, the last commit of the old layout).
# TestUpgradeFromV1 opens it with the current code. Run from the repo root:
#
#   bash internal/gateway/testdata/make-v1-db.sh
#
# It needs Go and network access to build the old commit. The key, the
# secret key and the pasted provider key below are made up for the test.
set -euo pipefail
OLD=ed442ef
out=$(pwd)/internal/gateway/testdata
work=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; git worktree remove --force "$work/src" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
git worktree add -q "$work/src" "$OLD"
(cd "$work/src" && CGO_ENABLED=0 go build -o "$work/bin/" ./cmd/tiny-ai-gateway ./cmd/mockllm)

export TINY_AIGW_SECRET_KEY=v1-fixture-secret-key-not-a-real-one
cat > "$work/gateway.yaml" <<YAML
auto_providers: false
providers:
  - {name: mock, kind: openai_compatible, base_url: "http://127.0.0.1:19999/v1", allow_private: true}
models:
  - {name: fast, provider: mock, upstream_model: mock_tokens5, price: {input_per_mtok: 1000, output_per_mtok: 2000}}
routes:
  smart:
    deployments: [{model: mock/mock_fail503}]
    fallback: [fast]
defaults:
  key_limits: {rpm: 600}
  request_retention_days: 400
YAML
"$work/bin/mockllm" -addr 127.0.0.1:19999 &
db="$work/v1.db"
"$work/bin/tiny-ai-gateway" serve -db "$db" -config "$work/gateway.yaml" -addr 127.0.0.1:18080 -log-requests=false &
gw=$!
for _ in $(seq 50); do curl -fs http://127.0.0.1:18080/health >/dev/null && break; sleep 0.2; done

# A provider whose key was pasted on the admin page: stored sealed (enc:).
version=$(curl -fs http://127.0.0.1:18080/backstage/api/config/all | grep -o "\"version\":[0-9]*" | cut -d: -f2)
curl -fs -X PUT -H 'Content-Type: application/json' http://127.0.0.1:18080/backstage/api/config/providers/pasted \
  -d "{\"version\":$version,\"provider\":{\"kind\":\"openai_compatible\",\"base_url\":\"http://127.0.0.1:19999/v1\",\"allow_private\":true,\"keys\":[{\"paste\":\"sk-pasted-fixture\"}]}}" >/dev/null

key=$("$work/bin/tiny-ai-gateway" keys create -db "$db" -name fixture -budget 5 -models fast,smart,pasted/mock_tokens3 | grep -o 'tgw_[A-Za-z0-9_]*')
"$work/bin/tiny-ai-gateway" keys bodies -db "$db" "$key" on >/dev/null
"$work/bin/tiny-ai-gateway" keys create -db "$db" -name revoked-one >/dev/null
revoked=$("$work/bin/tiny-ai-gateway" keys list -db "$db" -json | sed -E 's/.*"id":"([A-Za-z0-9]+)","name":"revoked-one".*/\1/')
"$work/bin/tiny-ai-gateway" keys revoke -db "$db" "$revoked" >/dev/null
sleep 1.5 # the running gateway picks up new keys within a second
for m in fast smart pasted/mock_tokens3; do
  curl -fs http://127.0.0.1:18080/v1/chat/completions -H "Authorization: Bearer $key" \
    -d "{\"model\":\"$m\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}" >/dev/null
done
sleep 1.5 # the usage writer flushes every second
kill -TERM $gw
wait $gw || true
cp "$db" "$out/v1.db"
echo "$key" > "$out/v1-key.txt"
echo "wrote $out/v1.db and v1-key.txt"
