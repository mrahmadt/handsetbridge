# Local feasibility results: 2026-12-10

These are three **separate experiments**, not an end-to-end product or a release.
No carrier SMS was sent. The Mac did not enumerate a physical Android USB device
when checked, even though the operator had connected a phone. USB diagnostics
did not access messages, phone numbers or credentials.

| Experiment | Observation | Does not establish |
|---|---|---|
| Android -> Go receipt sink | Stock API 37 virtual modem, 5 distinct synthetic incoming messages: 1 before install and 4 during capture. All 5 matched the default app's provider text, direction, row ID and probe fingerprint. Four broadcast receipts had part counts `1, 1, 2, 1`; the corpus included Arabic and a 2-part message. | A physical install, real carrier segmentation, outgoing/default-app sends, deletion reconciliation or dual-SIM routing. |
| TLS and recovery | Android's app connected to the loopback sink through the emulator's host alias over authenticated WSS. After a sink restart an offline event arrived in 3.6 s in the earlier run and 1.5 s in the final run. The harness observed the Android default network switch Wi-Fi -> cellular -> Wi-Fi and committed a new fixture on each. Receipts were contiguous; the journal contained no duplicate provider events, message bodies, address or credential. | Modem/network latency guarantees. The **debug-only** build trusted one short-lived lab CA for `10.0.2.2` only. Production trust settings were not changed. |
| Default app / stop | Google Messages remained the role holder before, during and after; the OS granted capture/LAN permissions through its own prompts. `SEND_SMS` was not granted. No process or new receipt during 33 s after force-stop. | All behavior of Google Messages, Samsung firmware, real Doze/force-stop timelines, or a normally installed owner-signed APK. This was an ADB-installed debug fixture. |
| SQLCipher and Go | A pinned SQLCipher 4.21.0 Community and `go-sqlite3` v1.14.53 ran on Linux arm64 and amd64 in local Docker. FTS5, tenant-filtered search fixture, memory-only temp storage build option, nonempty sealed DB/live WAL, wrong-key rejection and search after a closed-DB copy/restore all passed. | A production tenant repository, online backup, full restore including send attempts, damage recovery, key rotation, small-hardware performance, or physical x86 testing. |
| Official MCP client | Official Go SDK v1.9.1 on both ends, real TLS loopback, Streamable HTTP 2026-07-28. Two random bearer credentials called a metadata-only listing fixture using JSON and request-scoped SSE. Each saw only its own offline device and the correct last-sync time (including null); revocation denied the next call without interrupting the other client. | A deployed gateway, search/send, full isolation, OAuth, n8n or web-connector compatibility. The fixture has no persistent keys, real phone data or remote send capability. |
| Android send reporting | Regression demonstrated a forwarded-only GSM report was wrongly labeled delivered. Only a 3GPP status-report PDU with TP-ST `0x00` for **each** submitted part now confirms delivery. Forwarded, replaced, reserved and unsupported-format reports cannot establish delivery. | Carrier evidence or read receipts; 3GPP2 decoding is not implemented. No real send was needed to reproduce this error. |
| Local packaging | Unsigned probe APK from two independent source directories (`--offline --no-build-cache`) matched byte-for-byte on this Mac. A local OCI archive contains the probe sink for linux/amd64 and linux/arm64. | Cross-host reproducibility, a signed release, complete gateway image or verified native NAS/Raspberry Pi support. |

### Reproduce the emulator experiment

The final run, using the corrected delivery-report code, exited 0:

```text
Default SMS before install: com.google.android.apps.messaging
Capture and LAN permissions granted through OS prompts; SEND_SMS not granted.
Online fixture: broadcast and provider receipts committed.
Sink restart to catch-up: 1.5s (one observation).
WIFI -> CELLULAR -> WIFI. Counts: {'provider': 5, 'heartbeat': 2, 'incoming': 4}. Broadcast part counts: [1, 1, 2, 1].
No process or new receipt during 33s after explicit force-stop.
Exact provider text, direction and local fingerprints matched for all synthetic fixtures.
Default SMS after uninstall: com.google.android.apps.messaging
```

Use the Mac's Android SDK (`ANDROID_HOME`, `adb`, `avdmanager` on PATH), the
installed `system-images;android-37.0;google_apis_playstore;arm64-v8a` image,
JDK 17, Go, Python 3 and OpenSSL 3+. From the workspace root:

```sh
TMPDIR=/tmp python3 prototype/emulator-lab/run.py --port 5580
```

Use an unused even port. The harness creates its **own** AVD in a private
temporary directory, checks its name and emulator identity and will not select
an existing phone. It builds from a private copy of the probe, generates its
own CA/key/token and deletes the lab files on exit. The app grants no permissions
itself. There are no `pm grant`, installer allowlist, role-change or provider-write
commands. Synthetic inputs go only to `adb emu sms send` on that virtual modem;
no outbound SMS command is called. The read-only instrumentation oracle runs
after the force-stop observation. Nothing about its ADB install counts as T01.

### Reproduce the storage and MCP experiments

```sh
docker buildx build --platform linux/arm64,linux/amd64 \
  --output type=local,dest=/tmp/yana-storage-proof prototype/storage
(cd prototype/mcp-lab && go test -race -count=1 -v ./... && go vet ./...)
```

Use a **local** Docker builder and an empty output directory. The storage build
exports only `proof.txt` per platform. The SQLCipher library is built from a
checksum-pinned upstream archive, with FTS5 and `SQLITE_TEMP_STORE=3` and without
extension loading. The Go driver uses an in-memory main database and attaches the
keyed store on a pinned connection. This avoids initial driver PRAGMAs on an
unkeyed disk database. Any production pool must attach/key **every connection**
and enforce qualified tenant-scoped queries; the lab is not that implementation.
Native SQLCipher error logs from the deliberate wrong-key read are expected.

### Local container limitation

On this Apple Silicon Mac the unmodified arm64 sink passed Compose startup,
normal TLS verification, the `/healthz` check and rejection of unauthenticated
`/probe`. Under Docker's **amd64 emulation**, verified TLS 1.3 AES-128/256-GCM
worked but ChaCha20-Poly1305 failed with a bad-record-MAC alert. Masking AVX2
**only in the emulated test process** made ChaCha20 and the Compose smoke pass.
The image and default Compose file do not apply that mask. No TLS checks were
disabled. Test on a native x86-64 host before claiming amd64 compatibility.

Use [the lab sink instructions](../../prototype/README.md) to load the archive.
The physical next step is still [normal-install intake](device-runbook.md)
with an authorized USB phone or on-device operator, a secure owner signer and
a known consenting test destination.

### API37 local-network permission denial follow-up (2026-12-11)

The emulator harness was extended to deny `ACCESS_LOCAL_NETWORK` through the
normal Android permission dialog before opening the WSS connection. With the
same loopback sink, certificate and token later used for the positive control,
the sink received no telemetry during the six-second denied-permission window.
The app's Stop control was used, permission was granted through the OS dialog,
and the same endpoint then authenticated and received the queued events. This
shows the denial and allowed paths for the API37 emulator; it does not test the
public-Internet route or a physical API37 device.

The full revised harness run exited 0. It also repeated the previous synthetic
capture/replay experiment: default SMS role unchanged, no `SEND_SMS` grant,
five provider events, four broadcast events (one two-part), contiguous journal
sequence, Wi-Fi-to-cellular-to-Wi-Fi, and no process/new event after explicit
force-stop. Reconnect catch-up measured 8.1 seconds on the first run and
5.0 seconds on the retained repeat; two observations are not a latency
distribution or guarantee. Retained output: session
`files/local-lan-denial-lab.log`. No carrier or recipient SMS was involved.

### API37 notification permission denial follow-up (2026-12-11)

The emulator harness denied `POST_NOTIFICATIONS` through the Android
permission UI. Starting capture remained blocked and displayed
`Capture and notification permissions are required for this visible probe.`
After granting the permission through the OS UI, the harness continued through
the LAN denial/grant test and the full synthetic capture/replay suite. This
verifies the probe's permission gate and explanation on API37 only; it does not
establish notification visibility or foreground-service behavior on physical
Pixel/Samsung firmware.

The full run exited 0. The default SMS role remained Google Messages before
install and after uninstall; `SEND_SMS` remained ungranted. The lab again
observed five provider events, four incoming broadcast events (one
two-part), Wi-Fi-to-cellular-to-Wi-Fi, sink restart replay, contiguous
sequences, and no process or new receipt for 33 seconds after force-stop.
Reconnect catch-up measured 1.0 seconds in this single run, not a latency
guarantee. Retained output: session `files/notification-denial-lab.log`.
No carrier or recipient SMS was involved.
