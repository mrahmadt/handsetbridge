#!/usr/bin/env bash
# Test the runtime image with a client outside the container, not just its loopback probe.
set -euo pipefail
umask 077
image=${1:?usage: verify-gateway.sh IMAGE EXPECTED_VERSION}
version=${2:?missing expected version}
cd "$(dirname "$0")/../.."

actual=$(docker run --rm --network none "$image" version)
if [[ "$actual" != "handsetbridge-gateway $version" ]]; then
  echo "Expected gateway $version, got $actual" >&2
  exit 1
fi
docker run --rm --network none --entrypoint test "$image" -s /usr/share/licenses/handsetbridge-gateway/sqlcipher/LICENSE.md

work=$(mktemp -d)
container=
cleanup() {
  status=$?
  if [[ -n "$container" ]]; then
    if (( status != 0 )); then docker logs --tail 30 "$container" >&2 || true; fi
    docker rm -f "$container" >/dev/null || status=1
  fi
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
mkdir "$work/data" "$work/secrets"
HB_DEV_CA_DIR="$work/ca" HB_TLS_DIR="$work/tls" HB_APP_CA_OUT="$work/app-ca.crt" \
  sh scripts/make-dev-tls.sh localhost >/dev/null
mounts=(--user "$(id -u):$(id -g)" -v "$work/data:/data" -v "$work/secrets:/secrets" -v "$work/tls:/tls:ro")
db=(--db /data/gateway.db --key-file /secrets/db.key)
docker run --rm --network none "${mounts[@]}" "$image" init "${db[@]}"
docker run --rm --network none "${mounts[@]}" "$image" create-api-key "${db[@]}" \
  --client-name smoke --grants metadata --expires-in 1h > "$work/key.txt"
key=$(sed -n 's/^API key (shown once): //p' "$work/key.txt")
: "${key:?gateway did not issue an API key}"

container=$(docker create --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -p 127.0.0.1::8443 "${mounts[@]}" "$image" serve "${db[@]}" \
  --tls-cert /tls/fullchain.pem --tls-key /tls/tls.key --listen 0.0.0.0:8443)
docker start "$container" >/dev/null
address=$(docker port "$container" 8443/tcp)
[[ "$address" == 127.0.0.1:* ]] || { echo 'Expected a loopback-only gateway' >&2; exit 1; }
for attempt in {1..30}; do
  if docker exec "$container" handsetbridge-gateway healthcheck 2>/dev/null; then break; fi
  if (( attempt == 30 )); then echo 'Gateway did not become healthy' >&2; exit 1; fi
  sleep 1
done
request=(curl --fail --silent --show-error --max-time 10 --noproxy '*' --cacert "$work/ca/ca.pem")
"${request[@]}" "https://$address/healthz" > "$work/health.json"
jq -e '.status == "ok"' "$work/health.json" >/dev/null
printf 'Authorization: Bearer %s\n' "$key" |
  "${request[@]}" --header @- --header 'Content-Type: application/json' --data '{}' \
    "https://$address/api/v1/list_devices" > "$work/devices.json"
jq -e '.items == []' "$work/devices.json" >/dev/null
echo "$actual: HTTPS and authenticated API passed"
