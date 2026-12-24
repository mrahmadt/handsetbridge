#!/bin/sh
# Create the HandsetBridge release signing key. Run this once, on a trusted machine.
#
#   scripts/release/create-keystore.sh [path/to/handsetbridge-release.jks]
#
# keytool asks for the password interactively, so it never lands in shell history.
# Keep the keystore and password backed up offline: if they are lost, installed
# apps cannot be upgraded; if they leak, someone else can publish "updates".
set -eu

out=${1:-handsetbridge-release.jks}
alias=${HB_RELEASE_KEY_ALIAS:-handsetbridge}

if [ -e "$out" ]; then
  echo "$out already exists; refusing to overwrite a signing key." >&2
  exit 1
fi
command -v keytool >/dev/null || { echo "keytool (JDK 17+) is required." >&2; exit 1; }

umask 077
keytool -genkeypair -v -keystore "$out" -storetype PKCS12 -alias "$alias" \
  -keyalg RSA -keysize 4096 -validity 10000 -dname "CN=HandsetBridge"

echo
echo "Created $out (alias $alias). Its certificate fingerprint, to publish in the README:"
keytool -list -v -keystore "$out" -alias "$alias" | sed -n 's/^[[:space:]]*SHA256: /SHA-256: /p'
cat <<NEXT

Next steps (see docs/RELEASING.md):
  * Local signed build: put storeFile, storePassword, keyAlias and keyPassword in
    android-app/release-signing.properties (gitignored) or HB_RELEASE_* variables.
  * GitHub Actions secrets for the Release workflow:
      base64 < "$out" | gh secret set HB_RELEASE_KEYSTORE_BASE64
      gh secret set HB_RELEASE_STORE_PASSWORD
      gh secret set HB_RELEASE_KEY_PASSWORD     # same as the store password for PKCS12
      printf %s "$alias" | gh secret set HB_RELEASE_KEY_ALIAS
NEXT
