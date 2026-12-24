# Releasing HandsetBridge

Build, test and sign on your own machine. Pushes, pull requests and tags
don't start builds or publish anything. GitHub Releases hosts the files you
upload manually. Users build the gateway from source with `./setup.sh`.

The `1.0.0-rc.1` APK and gateway support SMS only. Keep the
[experimental build](../gateway/README.md#experimental-build) separate.
Run commands from the repository root unless noted.

## One-time setup

1. **Create the Android signing key** on a trusted machine and back it up
   offline (password manager plus an offline copy):

   ```sh
   mkdir -p ~/secure
   scripts/release/create-keystore.sh ~/secure/handsetbridge-release.jks
   ```

   The script prints the certificate SHA-256 fingerprint. Publish it in the
   README's **Verify the download** section. Every future release must be
   signed with this key. If the key is lost, users can't upgrade; if it leaks,
   someone else can publish updates.

2. **Keep signing local.** Never upload the keystore or its passwords. The
   generated PKCS12 key uses the store password for both password entries.
   Set `HB_RELEASE_CERT_SHA256` from the trusted key record (64 hex digits,
   optional colons, no `SHA-256:` label), not from the APK being verified.

3. When creating the repository, select **Settings → Actions → General →
   Disable actions** to prevent even a future branch or pull request from
   running a workflow. Enable private vulnerability reporting and protect
   `main` without requiring hosted checks.

## Local signing configuration

On the signing machine, put the values in the gitignored
`android-app/release-signing.properties` and restrict it to your user:

```properties
storeFile=/absolute/path/handsetbridge-release.jks
storePassword=...
keyAlias=handsetbridge
keyPassword=...
```

Alternatively, export `HB_RELEASE_STORE_FILE`, `HB_RELEASE_STORE_PASSWORD`,
`HB_RELEASE_KEY_ALIAS` and `HB_RELEASE_KEY_PASSWORD`. Without any of them,
`assembleRelease` produces an unsigned APK. A partial configuration fails the
build. Replace the placeholder below with the recorded public fingerprint:

```sh
export HB_RELEASE_CERT_SHA256='OWNER_CERTIFICATE_FINGERPRINT'
```

## Local checks

Use Docker, OpenSSL, curl, jq, Python 3, JDK 17 and the Android SDK
(platform 37 and build tools). Packaging also needs `shasum`. These checks
need no signing key or GitHub account. The gateway test target runs the SQLCipher race tests and
`go vet`. Run the native image check on each architecture you claim to support.

```sh
set -eu
version=1.0.0-rc.1
GATEWAY_IMAGE="handsetbridge-gateway:$version"
docker build --target test -t handsetbridge-gateway:test gateway
docker run --rm --network none handsetbridge-gateway:test \
  go test -race -tags 'libsqlite3 sqlite_omit_load_extension experimental_whatsapp' -count=1 ./...
docker build --target runtime --build-arg VERSION="$version" -t "$GATEWAY_IMAGE" gateway
scripts/release/verify-gateway.sh "$GATEWAY_IMAGE" "$version"
(cd android-app && ./gradlew testDebugUnitTest testReleaseUnitTest lintDebug lintRelease assembleDebug assembleRelease)
docker run --rm --network none -v "$PWD:/mnt:ro" koalaman/shellcheck:stable \
  --severity=warning setup.sh scripts/*.sh scripts/release/*.sh
python3 -m py_compile scripts/*.py scripts/e2e/*.py
```

The gateway check creates an encrypted test store, checks HTTPS and the
authenticated API on loopback, then removes the test container and store.
The in-container health check alone doesn't establish that clients can connect.

## Cutting a release

Update `versionName` and increase `versionCode` in `android-app/app/build.gradle.kts`.
Move the unreleased notes to `## [<version>] - <date>` in `CHANGELOG.md`,
update its compare links and review `THIRD_PARTY_NOTICES.md`. Commit the
intended changes. Use a clean checkout of that commit for the [local checks](#local-checks)
and [emulator matrix](#emulator-matrix). Substitute the release version
throughout. Configure local signing before packaging.

```sh
set -eu
version=1.0.0-rc.1
export HB_RELEASE_CERT_SHA256="${HB_RELEASE_CERT_SHA256:?Set the trusted owner fingerprint}"
test "$(sed -n 's/^ *versionName = "\(.*\)"/\1/p' android-app/app/build.gradle.kts)" = "$version"
grep -Fq "## [$version] - " CHANGELOG.md
(cd android-app && ./gradlew :app:clean :app:assembleRelease)
signed=android-app/app/build/outputs/apk/release/app-release.apk
scripts/release/verify-apk.sh "$signed" "$version"
dist=$(mktemp -d)
cp "$signed" "$dist/HandsetBridge-$version.apk"
cp THIRD_PARTY_NOTICES.md "$dist/"
(cd "$dist" && shasum -a 256 "HandsetBridge-$version.apk" THIRD_PARTY_NOTICES.md > SHA256SUMS)
echo "Release files: $dist"
git rev-parse HEAD
```

Tag that exact commit `v1.0.0-rc.1` and push the tag when ready. In
**Releases → Draft a new release**, select the tag, mark it as a pre-release,
and include the changelog notes and signing fingerprint. Attach only the APK,
`THIRD_PARTY_NOTICES.md` and `SHA256SUMS`. Save the draft.

Download the files again. [Verify the draft APK](#verify-the-draft-apk) and
complete the [signed APK checks](#signed-apk-checks) and the
[release checklist](phase-2/release-checklist.md) before publishing manually.
Don't promote an RC to stable without the
[remaining device and soak checks](phase-2/release-checklist.md#before-stable-100).

## Emulator matrix

`scripts/e2e/emulator_e2e.py` builds a debug APK with a private test CA in a
scratch directory. It runs one disposable AVD per call and covers
pairing, history sync, inbound SMS, single and multipart sends with delivery
reports, idempotency, a gateway restart, an app process kill, network loss
with a queued send, a reboot, and optionally the instrumented tests. Disconnect
other devices and stop other emulators for `--instrumented`. The harness
deletes its AVD, gateway and temporary credentials by default.

```sh
set -e
docker build --target runtime -t handsetbridge-gateway:e2e gateway
sdk=${ANDROID_HOME:-$HOME/Library/Android/sdk}
for spec in '31;default' '33;default' '34;default' '35;default' \
            '36;google_apis' '37.0;google_apis_playstore'; do
  image="system-images;android-$spec;arm64-v8a"
  "$sdk/cmdline-tools/latest/bin/sdkmanager" "$image"
  scripts/e2e/emulator_e2e.py --instrumented --gateway-image handsetbridge-gateway:e2e \
    --image "$image" --report "e2e-api${spec%;*}.json"
done
```

On x86_64 hosts, substitute `x86_64` for `arm64-v8a`. Check `sdkmanager --list`
for the image names available on your host. Modem reports don't prove that
another handset received a message.

## Verify the draft APK

Put `HandsetBridge-1.0.0-rc.1.apk`, `THIRD_PARTY_NOTICES.md` and `SHA256SUMS`
from the same release in a separate directory. Set `downloads` to its absolute
path and export the independently published owner fingerprint as above.
Verification needs the Android SDK build tools and Python 3, not the private key.

```sh
set -e
: "${downloads:?Set the download directory}"
export HB_RELEASE_CERT_SHA256="${HB_RELEASE_CERT_SHA256:?Set the independently recorded owner fingerprint}"
version=1.0.0-rc.1
apk="$downloads/HandsetBridge-$version.apk"
(cd "$downloads" && shasum -a 256 -c SHA256SUMS)
scripts/release/verify-apk.sh "$apk" "$version"
```

The verifier checks the signer, package and version, the SMS components and
permissions, and the absence of the experimental services and development
trust overrides. Maintainers should also compare the download with the
original file using `cmp "$apk" "$dist/HandsetBridge-$version.apk"`.

## Signed APK checks

Use the verified download and the local gateway image built from the same
commit. Neither check rebuilds the APK nor installs a CA on Android. Both
compare the installed APK hash with the verified file and check the gateway version.

First confirm that the app **rejects** the local test CA. The expected result
is one passing check, a failed TLS handshake and no registered phone:

```sh
GATEWAY_IMAGE="handsetbridge-gateway:$version"
image='system-images;android-36;google_apis;arm64-v8a'
scripts/e2e/emulator_e2e.py --image "$image" --gateway-image "$GATEWAY_IMAGE" \
  --release-apk "$apk" --version "$version" --reject-private-ca \
  --report "$downloads/reject-api36.json"
```

Then test a **successful connection**. Use a dedicated test hostname you
control with a publicly trusted certificate. The host and emulator must both
reach it. Don't point it at a live gateway. Prepare a reverse proxy on the
test host, replacing `sms-test.example.com` below. This Caddy example is
for a host process, not a container with its own loopback:

```caddyfile
sms-test.example.com {
    @phone path /healthz /phone/pair /phone/ws
    handle @phone {
        reverse_proxy https://127.0.0.1:28443 {
            transport http {
                tls_server_name localhost
                tls_trust_pool file /etc/caddy/hb-test-ca.pem
            }
        }
    }
    handle {
        respond 404
    }
}
```

Start the harness. It prints a fresh `ca/ca.pem` path and waits up to five
minutes for `/healthz`. In a second terminal, copy **only** that public CA
certificate to `/etc/caddy/hb-test-ca.pem` and reload the test proxy. Keep
upstream certificate checks enabled. Leave the private portal, API and MCP
off this proxy. Caddy forwards WebSocket upgrades on `/phone/ws`.

```sh
scripts/e2e/emulator_e2e.py --image "$image" --gateway-image "$GATEWAY_IMAGE" \
  --release-apk "$apk" --version "$version" --release-origin https://sms-test.example.com \
  --report "$downloads/paired-api36.json"
```

Expect ten passing checks including history, single and multipart sends,
idempotency, gateway restart, offline queue and reboot. Review the actual
`submitted` or `delivered` outcomes. Debug process termination and instrumentation
don't run in release mode. Repeat both commands with
`image='system-images;android-37.0;google_apis_playstore;arm64-v8a'`, new report
names and the new upstream CA. Remove the test route and test CA afterwards.

Finally, [install the downloaded file](phase-2/deployment.md#install-handsetbridge-on-the-phone)
without adb on a physical test phone. Pair with a separate test deployment
using trusted HTTPS, confirm sync, send an authorized SMS to a controlled
number and check receipt and reconnect. The emulator uses adb permission
grants and a battery exemption, so it doesn't cover this installation path.
