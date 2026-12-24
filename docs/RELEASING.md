# Releasing HandsetBridge

This is the maintainer runbook for publishing a version. Users don't need it.

## One-time setup

1. **Create the Android signing key** on a trusted machine and back it up
   offline (password manager plus an offline copy):

   ```sh
   scripts/release/create-keystore.sh ~/secure/handsetbridge-release.jks
   ```

   The script prints the certificate SHA-256 fingerprint. Publish it in the
   README's **Verify the download** section. Every future release must be
   signed with this key. If the key is lost, users can't upgrade; if it leaks,
   someone else can publish updates.

2. **Add the Actions secrets** (Settings → Secrets and variables → Actions),
   using the commands the script prints:
   `HB_RELEASE_KEYSTORE_BASE64`, `HB_RELEASE_STORE_PASSWORD`,
   `HB_RELEASE_KEY_ALIAS`, `HB_RELEASE_KEY_PASSWORD`.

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
(cd android-app && ./gradlew assembleRelease)
scripts/release/verify-apk.sh android-app/app/build/outputs/apk/release/app-release.apk 1.0.0-rc.1
```

## Cutting a release

1. Update `versionName` and increase `versionCode` in
   `android-app/app/build.gradle.kts`. The tag must equal `v<versionName>`.
2. Move the **Unreleased** notes in `CHANGELOG.md` to a new
   `## [<version>] - <date>` section and update the compare links.
3. Run the checks:
   - `docker build --target test gateway`
   - `cd android-app && ./gradlew testDebugUnitTest lintRelease assembleRelease`
   - the emulator matrix (below)
   - a device check on at least one physical phone
4. Commit, then tag and push:

   ```sh
   git tag -s v1.0.0-rc.1 -m "HandsetBridge 1.0.0-rc.1"   # or -a if you don't sign tags
   git push origin main v1.0.0-rc.1
   ```

5. The **Release** workflow:
   - checks that the tag, `versionName` and `CHANGELOG.md` agree;
   - builds and tests the gateway natively on amd64 and arm64;
   - pushes `ghcr.io/<owner>/handsetbridge-gateway:<version>` with SBOM and
     provenance attestations;
   - builds and verifies the signed APK, adds checksums and provenance;
   - creates a **draft** GitHub release.

   Pre-release versions (with a `-`) are marked as pre-releases and don't
   move the `major.minor` image tag.
6. Review the draft. Download the APK, check it against `SHA256SUMS`, run
   `verify-apk.sh` and install it on a phone. Then publish the release.

## Emulator matrix

`scripts/e2e/emulator_e2e.py` runs one disposable AVD per call. It covers
pairing, history sync, inbound SMS, single and multipart sends with delivery
reports, idempotency, a gateway restart, an app process kill, network loss
with a queued send, a reboot, and the instrumented tests. It never touches
physical devices and deletes the AVD afterwards.

```sh
docker build --target runtime -t handsetbridge-gateway:local gateway
sdk=$HOME/Library/Android/sdk   # or $ANDROID_HOME
for api in 31 33 34 35; do
  "$sdk/cmdline-tools/latest/bin/sdkmanager" "system-images;android-$api;default;arm64-v8a"
  scripts/e2e/emulator_e2e.py --instrumented \
    --image "system-images;android-$api;default;arm64-v8a" --report "e2e-api$api.json"
done
```

On x86_64 hosts, use `x86_64` images. Use `google_apis` images for API
levels that have no `default` image (36 and later).
