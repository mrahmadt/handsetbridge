#!/bin/sh
# Check a HandsetBridge release APK before publishing it, or after downloading it.
#
#   scripts/release/verify-apk.sh HandsetBridge-1.0.0-rc.1.apk [expected-version]
#
# Set HB_RELEASE_CERT_SHA256 to the independently recorded owner fingerprint
# (hex, with optional colons) to verify identity as well as signature validity.
set -eu

apk=${1:?usage: $0 APK [expected-version]}
expected_version=${2:-}
sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}
build_tools=$(find "$sdk/build-tools" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -1)
[ -x "$build_tools/apksigner" ] || { echo "apksigner not found under $sdk/build-tools" >&2; exit 1; }

fail() { echo "FAIL: $*" >&2; exit 1; }

certs=$("$build_tools/apksigner" verify --verbose --print-certs --min-sdk-version 31 "$apk") ||
  fail "signature does not verify"
printf '%s\n' "$certs" | grep -Eq '^Verified using v(2|3|3\.1) scheme .*: true$' || fail "missing APK v2+ signature"
printf '%s\n' "$certs" | grep -qx 'Number of signers: 1' || fail "expected exactly one signer"
printf '%s\n' "$certs" | grep -q 'CN=Android Debug' && fail "signed with the debug key"
# Verbose output uses either "Signer #1" or a scheme prefix such as "V2 Signer:".
digest=$(printf '%s\n' "$certs" | sed -n 's/^.* certificate SHA-256 digest: //p' | sort -u)
[ "${#digest}" -eq 64 ] && printf '%s\n' "$digest" | grep -Eq '^[[:xdigit:]]{64}$' ||
  fail "missing or inconsistent signer fingerprint"
if [ -n "${HB_RELEASE_CERT_SHA256:-}" ]; then
  expected=$(printf '%s' "$HB_RELEASE_CERT_SHA256" | tr -d ':' | tr 'A-F' 'a-f')
  [ "$digest" = "$expected" ] || fail "unexpected signing certificate"
else
  echo "No owner fingerprint supplied; signer identity NOT checked." >&2
fi

badging=$("$build_tools/aapt2" dump badging "$apk")
package=$(printf '%s\n' "$badging" | sed -n "s/^package: name='\([^']*\)'.*/\1/p")
version=$(printf '%s\n' "$badging" | sed -n "s/^package: .* versionName='\([^']*\)'.*/\1/p")
[ "$package" = io.github.mrahmadt.handsetbridge ] || fail "unexpected package $package"
printf '%s\n' "$badging" | grep -q '^application-debuggable' && fail "APK is debuggable"
if [ -n "$expected_version" ] && [ "$version" != "$expected_version" ]; then
  fail "versionName $version, expected $expected_version"
fi

manifest=$("$build_tools/aapt2" dump xmltree --file AndroidManifest.xml "$apk")
if printf '%s\n' "$manifest" | grep -Eiq 'whatsapp|BIND_ACCESSIBILITY_SERVICE|BIND_NOTIFICATION_LISTENER_SERVICE|WAKE_LOCK|networkSecurityConfig'; then
  fail "experimental component, permission or development TLS override in manifest"
fi
for setting in allowBackup usesCleartextTraffic; do
  printf '%s\n' "$manifest" | grep -Eq ":$setting\\([^)]*\\)=(false|(\\(type 0x12\\))?0x0)$" || fail "$setting must be false"
done
for entry in android.permission.READ_SMS android.permission.SEND_SMS "$package.app.BridgeService" "$package.send.SmsResultReceiver" "$package.app.BootReceiver"; do
  printf '%s\n' "$manifest" | grep -Fq "\"$entry\"" || fail "missing $entry"
done
resources=$("$build_tools/aapt2" dump resources "$apk")
if printf '%s\n' "$resources" | grep -Eiq 'whatsapp|handsetbridge_dev_ca|network_security_config'; then
  fail "experimental or development resources in APK"
fi
python3 - "$apk" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as apk:
    dex = 0
    for item in apk.infolist():
        name = item.filename.lower()
        if "handsetbridge_dev_ca" in name or name.endswith((".pem", ".crt", ".key", ".jks", ".p12")):
            sys.exit("FAIL: embedded trust or key file")
        if name.endswith(".dex"):
            dex += 1
            code = apk.read(item)
            if any(marker in code for marker in (
                b"handsetbridge/whatsapp/", b"com.whatsapp", b"Sync WhatsApp messages",
                b"Allow WhatsApp sending", b"WhatsAppAccessibilityService", b"WhatsAppNotificationListener",
            )):
                sys.exit("FAIL: experimental implementation or activation UI in DEX")
    if not dex:
        sys.exit("FAIL: no DEX in APK")
PY

echo "Package: $package $version"
echo "SHA-256 digest: $digest"
