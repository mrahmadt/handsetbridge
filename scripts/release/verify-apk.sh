#!/bin/sh
# Check a HandsetBridge release APK before publishing it, or after downloading it.
#
#   scripts/release/verify-apk.sh HandsetBridge-1.0.0-rc.1.apk [expected-version]
#
# Verifies the APK signature (v2 or later), the package name, that it is not
# debuggable, and optionally the version; prints the signer certificate digest,
# which must match the fingerprint published in the README.
set -eu

apk=${1:?usage: $0 APK [expected-version]}
expected_version=${2:-}
sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}
build_tools=$(find "$sdk/build-tools" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -1)
[ -x "$build_tools/apksigner" ] || { echo "apksigner not found under $sdk/build-tools" >&2; exit 1; }

fail() { echo "FAIL: $*" >&2; exit 1; }

"$build_tools/apksigner" verify --min-sdk-version 31 "$apk" || fail "signature does not verify"
certs=$("$build_tools/apksigner" verify --print-certs "$apk")
printf '%s\n' "$certs" | grep -q 'CN=Android Debug' && fail "signed with the debug key"

badging=$("$build_tools/aapt2" dump badging "$apk")
package=$(printf '%s\n' "$badging" | sed -n "s/^package: name='\([^']*\)'.*/\1/p")
version=$(printf '%s\n' "$badging" | sed -n "s/^package: .* versionName='\([^']*\)'.*/\1/p")
[ "$package" = io.github.mrahmadt.handsetbridge ] || fail "unexpected package $package"
printf '%s\n' "$badging" | grep -q '^application-debuggable' && fail "APK is debuggable"
if [ -n "$expected_version" ] && [ "$version" != "$expected_version" ]; then
  fail "versionName $version, expected $expected_version"
fi

echo "Package: $package $version"
printf '%s\n' "$certs" | sed -nE 's/^Signer #1 certificate (DN|SHA-256 digest): /\1: /p'
