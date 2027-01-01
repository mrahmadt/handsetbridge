# Contributing to HandsetBridge

Thanks for helping. Bug reports, device compatibility reports, documentation
fixes and code are all welcome.

## Ground rules

- Be kind; see the [Code of Conduct](CODE_OF_CONDUCT.md).
- Never include real phone numbers, message text, API keys, pairing codes or
  database keys in issues, logs, screenshots, tests or commits. Use synthetic
  values such as `+15555550100`.
- Report vulnerabilities privately, as described in [SECURITY.md](SECURITY.md).
- Open an issue before starting large changes so we can agree on the design.
  Product boundaries are in [PRODUCT.md](PRODUCT.md).

## Device compatibility reports

The most valuable contribution right now is testing on phones we don't have.
Use the **Device compatibility report** issue form. Include the phone model,
Android version, carrier type (physical SIM, eSIM, dual SIM) and which steps
worked: install, pairing, history sync, live inbound, sending, delivery
reports, and reconnecting after a reboot or a network change.

## Development setup

| Component | Requirements | Fast check |
|---|---|---|
| Gateway (`gateway/`) | Docker (the build needs SQLCipher; plain `go test` on the host is not supported) | `docker build --target test gateway` |
| Android app (`android-app/`) | JDK 17, Android SDK with platform 37.1 | `cd android-app && ./gradlew testDebugUnitTest lintDebug assembleDebug` |
| Emulator end-to-end | Docker, JDK 17, Android SDK emulator and a system image | `scripts/e2e/emulator_e2e.py --image 'system-images;android-34;default;arm64-v8a'` |

Build the gateway image used by the end-to-end harness with
`docker build --target runtime -t handsetbridge-gateway:local gateway`.
See the [gateway](gateway/README.md) and [Android](android-app/README.md)
READMEs for details, and [docs/RELEASING.md](docs/RELEASING.md) for releases.

To test on a phone over Wi-Fi, create a private development CA with
`scripts/make-dev-tls.sh <LAN-IP>`. Debug builds trust that CA only when the
script has written it; the certificate and keys are gitignored.

## Pull requests

1. Keep changes focused, and update the relevant docs and `CHANGELOG.md`
   (under **Unreleased**).
2. Add or update tests for behaviour you change. Security-sensitive changes
   (auth, scopes, pairing, sending, webhooks) need tests for both the allowed
   and the denied paths.
3. Run the relevant [local checks](docs/RELEASING.md#local-checks) and include
   the commands, results and any skipped checks in the pull request. Opening
   a pull request doesn't start a build.
4. Never change the wire protocol, database schema or API contract without
   a migration and a version note in the relevant document.

By contributing, you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE).
