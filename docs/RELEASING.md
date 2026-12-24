# Releasing HandsetBridge

The `1.0.0-rc.1` APK and gateway support SMS only. Keep the
[experimental build](../gateway/README.md#experimental-build) out of release
jobs. Check the [release checklist](phase-2/release-checklist.md) before
publishing. Run commands from the repository root unless noted.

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

2. **Add the Actions secrets** (Settings → Secrets and variables → Actions),
   using the commands the script prints:
   `HB_RELEASE_KEYSTORE_BASE64`, `HB_RELEASE_STORE_PASSWORD`,
   `HB_RELEASE_KEY_ALIAS`, `HB_RELEASE_KEY_PASSWORD`. The generated PKCS12
   key uses the store password for both password entries.

   Under **Variables**, set `HB_RELEASE_CERT_SHA256` to the SHA-256 fingerprint
   recorded when you created the key (64 hex digits, optional colons, no
   `SHA-256:` label). This is public. Do not copy it from the APK being
   verified. The release workflow fails on a missing or mismatched fingerprint.

3. **Repository settings:** enable private vulnerability reporting
   (Security → Settings), Dependabot alerts and security updates, and
   CodeQL default setup. Protect `main` (require the CI checks). After the
   first release, make the `handsetbridge-gateway` package public and link it
   to the repository in its GHCR package settings.

## Local signed build (optional)

Put the values in the gitignored `android-app/release-signing.properties`:

```properties
storeFile=/absolute/path/handsetbridge-release.jks
storePassword=...
keyAlias=handsetbridge
keyPassword=...
```

Alternatively, export `HB_RELEASE_STORE_FILE`, `HB_RELEASE_STORE_PASSWORD`,
`HB_RELEASE_KEY_ALIAS` and `HB_RELEASE_KEY_PASSWORD`. Without any of them,
`assembleRelease` produces an unsigned APK. A partial configuration fails the
build. Then:

```sh
export HB_RELEASE_CERT_SHA256='OWNER_CERTIFICATE_FINGERPRINT'
(cd android-app && ./gradlew assembleRelease)
scripts/release/verify-apk.sh android-app/app/build/outputs/apk/release/app-release.apk 1.0.0-rc.1
```

Replace `OWNER_CERTIFICATE_FINGERPRINT` with the value from your trusted
key record. Without it the standalone verifier checks the signature and
packaging but can't confirm the owner's identity.

## Cutting a release

1. Update `versionName` and increase `versionCode` in
   `android-app/app/build.gradle.kts`. The tag must equal `v<versionName>`.
2. Move the **Unreleased** notes in `CHANGELOG.md` to a new
   `## [<version>] - <date>` section and update the compare links.
3. Run the checks:
   - `docker build --target test gateway`
   - `(cd android-app && ./gradlew testDebugUnitTest testReleaseUnitTest lintDebug lintRelease assembleDebug assembleRelease)`
   - the emulator matrix (below)
   - a device check on at least one physical phone
4. Commit and push the intended revision to `main`. Wait for hosted CI on
   that commit. CI checks both gateway builds and tests release packaging
   with a disposable signer, without the owner's secrets. Then tag the same
   commit and push the tag:

   ```sh
   git tag -s v1.0.0-rc.1 -m "HandsetBridge 1.0.0-rc.1"   # or -a if you don't sign tags
   git push origin v1.0.0-rc.1
   ```

5. The **Release** workflow:
   - checks that the tag, `versionName` and `CHANGELOG.md` agree;
   - builds and tests the gateway natively on amd64 and arm64;
   - uploads per-platform images with SBOMs and provenance, then checks
     each digest on its native runner with an external HTTPS client;
   - builds and verifies the signed APK, adds checksums and provenance;
   - publishes the multi-arch `ghcr.io/<owner>/handsetbridge-gateway:<version>`
     tag only after APK verification;
   - creates a **draft** GitHub release.

   Pre-release versions (with a `-`) are marked as pre-releases and don't
   move the `major.minor` image tag.
6. The GitHub release is a draft, but the GHCR tag already exists. Verify
   the draft APK, run both signed APK checks below and try the downloaded
   file on a physical phone before publishing. Don't promote an RC to stable
   without the [remaining device and soak checks](phase-2/release-checklist.md#before-stable-100).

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
from the same draft in a separate directory. Set `dist` to its absolute path,
substitute the actual repository name if different, and export the owner
fingerprint as above. Use the exact `ghcr.io/...@sha256:...` image reference
in the draft for `GATEWAY_IMAGE`. Authenticate to GHCR first if it's private.

```sh
set -e
: "${dist:?Set the draft download directory}"
: "${HB_RELEASE_CERT_SHA256:?Set the independently recorded owner fingerprint}"
: "${GATEWAY_IMAGE:?Set the gateway image by digest}"
version=1.0.0-rc.1
apk="$dist/HandsetBridge-$version.apk"
(cd "$dist" && shasum -a 256 -c SHA256SUMS)
gh attestation verify "$apk" --repo mrahmadt/handsetbridge
scripts/release/verify-apk.sh "$apk" "$version"
docker pull "$GATEWAY_IMAGE"
bash scripts/release/verify-gateway.sh "$GATEWAY_IMAGE" "$version"
```

Run the gateway check on native hardware with Docker, OpenSSL, curl and jq.
It creates an encrypted test store, checks HTTPS and the authenticated API
on loopback, and removes the test container and store. A passing in-container
health check alone doesn't establish that other clients can connect.

The verifier checks the signer, package and version, the SMS components and
permissions, and the absence of the experimental services and development
trust overrides. The following runs use the same shell variables. Neither
rebuilds the APK nor installs a CA on Android. Both compare the installed
APK hash with the verified file and check the gateway version.

## Signed APK checks

First confirm that the app **rejects** the local test CA. The expected result
is one passing check, a failed TLS handshake and no registered phone:

```sh
image='system-images;android-36;google_apis;arm64-v8a'
scripts/e2e/emulator_e2e.py --image "$image" --gateway-image "$GATEWAY_IMAGE" \
  --release-apk "$apk" --version "$version" --reject-private-ca \
  --report "$dist/reject-api36.json"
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
  --report "$dist/paired-api36.json"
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
