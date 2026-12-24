#!/bin/sh
set -eu
umask 077

fail() { printf 'Setup stopped: %s\n' "$*" >&2; exit 1; }
compose() { docker compose -f compose.yaml "$@"; }

domain=
case "${1:-}" in
  -h|--help)
    echo "Usage: ./setup.sh [--domain sms.example.com]"
    echo "Default: local HTTPS only. --domain publishes the phone and app endpoints on ports 80/443 via Caddy."
    exit 0 ;;
  --domain)
    [ "$#" -eq 2 ] || fail "Supply one public hostname, e.g. --domain sms.example.com"
    domain=$2
    case "$domain" in ''|*[!A-Za-z0-9.-]*) fail "Use a hostname without a scheme, port or path." ;; esac
    [ "${#domain}" -le 253 ] && printf '%s\n' "$domain" | LC_ALL=C grep -Eq '^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$' ||
      fail "Supply a valid public DNS name, e.g. sms.example.com" ;;
  *) [ "$#" -eq 0 ] || fail "Usage: ./setup.sh [--domain sms.example.com]" ;;
esac

root=$(CDPATH='' cd "$(dirname "$0")" && pwd)
cd "$root/gateway"
command -v docker >/dev/null || fail "Install Docker with Docker Compose first."
docker info >/dev/null 2>&1 || fail "Start Docker and check your Docker permissions."
docker compose version >/dev/null || fail "Install the Docker Compose plugin."
command -v openssl >/dev/null || fail "Install OpenSSL to set up HTTPS."
export HB_PUBLIC_DOMAIN="$domain"
compose config -q
proxy=$(compose --profile public ps -a -q proxy)
if [ -n "$proxy" ] && [ -z "$domain" ]; then
  fail "A public proxy is already configured. Rerun with its --domain hostname."
fi

for path in data secrets backups tls tls/tls.key tls/fullchain.pem tls/ca.crt ../.dev-ca ../.dev-ca/ca.key ../.dev-ca/ca.pem; do
  [ ! -L "$path" ] || fail "Refusing to modify a symbolic link: $path"
done
mkdir -p data secrets backups tls
if [ ! -e tls/fullchain.pem ] && [ ! -e tls/tls.key ]; then
  if [ -e ../.dev-ca/ca.key ] || [ -e ../.dev-ca/ca.pem ]; then
    [ -s ../.dev-ca/ca.key ] && [ -s ../.dev-ca/ca.pem ] || fail "Restore the missing part of .dev-ca before retrying."
  fi
  echo "Creating a private HTTPS certificate for the gateway and owner portal..."
  HB_DEV_CA_DIR="$root/.dev-ca" HB_TLS_DIR="$PWD/tls" HB_APP_CA_OUT="$PWD/tls/ca.crt" \
    "$root/scripts/make-dev-tls.sh" localhost gateway >/dev/null
fi
[ -s tls/fullchain.pem ] && [ -s tls/tls.key ] || fail "Restore both gateway/tls/fullchain.pem and gateway/tls/tls.key."
openssl x509 -in tls/fullchain.pem -noout -checkend 0 >/dev/null || fail "Check the gateway TLS certificate and renew it if expired."
if [ -n "$domain" ]; then
  command -v curl >/dev/null || fail "Install curl for the public HTTPS readiness check."
  openssl verify -partial_chain -CAfile tls/fullchain.pem -verify_hostname localhost tls/fullchain.pem >/dev/null ||
    fail "The bundled proxy needs a gateway certificate that covers localhost."
fi

# Linux bind mounts use the image's numeric UID. Docker Desktop maps host files.
if [ "$(uname -s)" = Linux ]; then
  as_root() {
    if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi
  }
  as_root chmod 700 data secrets backups
  as_root chmod 600 tls/tls.key
  as_root chmod 711 tls
  as_root chmod 644 tls/fullchain.pem
  as_root chown 10001:10001 data secrets backups tls/tls.key
else
  chmod 700 data secrets backups tls
  chmod 600 tls/tls.key
fi

echo "Building HandsetBridge (the first build runs the gateway test suite)..."
docker build --target runtime -t handsetbridge-gateway:local .
compose run --rm -T setup init --if-missing --db /data/gateway.db --key-file /secrets/db.key
echo "Back up gateway/secrets/db.key separately. Losing it makes the database and backups unreadable."
compose up -d --wait --wait-timeout 60 gateway
compose exec -T gateway handsetbridge-gateway healthcheck --url https://127.0.0.1:9443/

origin=
if [ -n "$domain" ]; then
  origin="https://$domain"
  echo "Starting Caddy on ports 80/443 for $origin and waiting for trusted HTTPS..."
  compose up -d --wait --wait-timeout 60 proxy
  attempts=0
  until curl -fs --noproxy '*' --max-time 5 --resolve "$domain:443:127.0.0.1" "$origin/healthz" | grep -q '"status":"ok"'; do
    attempts=$((attempts + 1))
    [ "$attempts" -lt 30 ] || fail "Public HTTPS not ready. Check DNS, ports 80/443 and 'docker compose -f gateway/compose.yaml --profile public logs proxy', then rerun with --domain."
    sleep 3
  done
  echo "Public gateway: $origin"
else
  echo "Local gateway: https://127.0.0.1:8443 (not reachable from a remote phone)"
fi

if [ -f tls/ca.crt ]; then
  echo "Trust gateway/tls/ca.crt in a dedicated browser profile for https://localhost:9443/"
else
  echo "Open the private HTTPS hostname on your certificate on port 9443."
fi
compose exec -T gateway handsetbridge-gateway setup-admin --if-needed \
  --db /data/gateway.db --key-file /secrets/db.key --origin "$origin"
