#!/bin/sh
# Create a private development CA and a gateway certificate for trying
# HandsetBridge on a LAN or with a debug APK. Not for production: use a
# certificate from a public CA there.
#
#   scripts/make-dev-tls.sh 192.168.1.50 gateway.lan
#
# Writes:
#   gateway/tls/fullchain.pem                      server certificate + CA
#   gateway/tls/tls.key                            server key (mode 0600)
#   android-app/app/src/devCa/res/raw/handsetbridge_dev_ca.crt
#                                                  public CA the debug APK trusts
#   .dev-ca/ca.key, .dev-ca/ca.pem                 CA key (keep private) and cert
#
# Rebuild and reinstall the debug APK afterwards so it trusts the new CA.
# Override the output locations with HB_DEV_CA_DIR, HB_TLS_DIR and HB_APP_CA_OUT.
set -eu

if [ "$#" -lt 1 ]; then
  echo "usage: $0 HOST_OR_IP [HOST_OR_IP...]" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/.." && pwd)
ca_dir=${HB_DEV_CA_DIR:-$root/.dev-ca}
tls_dir=${HB_TLS_DIR:-$root/gateway/tls}
app_ca_out=${HB_APP_CA_OUT:-$root/android-app/app/src/devCa/res/raw/handsetbridge_dev_ca.crt}

umask 077
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$ca_dir" "$tls_dir" "$(dirname "$app_ca_out")"

san="DNS:localhost,IP:127.0.0.1"
for name in "$@"; do
  case "$name" in localhost|127.0.0.1) continue ;; esac
  case "$name" in
    *[!0-9.]* ) case "$name" in *:*) san="$san,IP:$name" ;; *) san="$san,DNS:$name" ;; esac ;;
    * ) san="$san,IP:$name" ;;
  esac
done

if [ ! -f "$ca_dir/ca.key" ] || [ ! -f "$ca_dir/ca.pem" ]; then
  cat > "$work/ca.cnf" <<'EOF'
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = HandsetBridge development CA
[ext]
basicConstraints = critical,CA:TRUE,pathlen:0
keyUsage = critical,keyCertSign,cRLSign
subjectKeyIdentifier = hash
EOF
  openssl ecparam -name prime256v1 -genkey -noout -out "$ca_dir/ca.key"
  openssl req -x509 -new -key "$ca_dir/ca.key" -sha256 -days 3650 \
    -config "$work/ca.cnf" -out "$ca_dir/ca.pem"
fi

cat > "$work/server.cnf" <<EOF
[req]
distinguished_name = dn
prompt = no
[dn]
CN = HandsetBridge gateway
[ext]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = serverAuth
subjectAltName = $san
EOF

openssl ecparam -name prime256v1 -genkey -noout -out "$work/server.key"
openssl req -new -key "$work/server.key" -config "$work/server.cnf" -out "$work/server.csr"
openssl x509 -req -in "$work/server.csr" -CA "$ca_dir/ca.pem" -CAkey "$ca_dir/ca.key" \
  -CAcreateserial -CAserial "$work/ca.srl" -sha256 -days 365 \
  -extfile "$work/server.cnf" -extensions ext -out "$work/server.pem"

cat "$work/server.pem" "$ca_dir/ca.pem" > "$tls_dir/fullchain.pem"
chmod 0644 "$tls_dir/fullchain.pem"
cp "$work/server.key" "$tls_dir/tls.key"
chmod 0600 "$tls_dir/tls.key"
cp "$ca_dir/ca.pem" "$app_ca_out"
chmod 0644 "$app_ca_out"

echo "Gateway certificate: $tls_dir/fullchain.pem (valid 365 days, names: $san)"
echo "Gateway key:         $tls_dir/tls.key"
echo "Debug APK trust CA:  $app_ca_out"
echo "CA private key:      $ca_dir/ca.key (keep private; never ship it)"
echo "Next: rebuild and reinstall the debug APK, then restart the gateway."
