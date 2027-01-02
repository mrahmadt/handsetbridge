# Deploying HandsetBridge

To connect your first phone, [install the gateway](#one-command-setup),
[open the private admin portal](#private-owner-portal),
[create the owner account and enable MFA](#create-the-admin-account-and-enable-mfa),
then [add your Android device](#add-an-android-device). You can confirm the
connection without sending an SMS or creating an API key.

Already installed? [Sign in again](#sign-in-again), [recover owner access](#recover-owner-access)
or [connect an app](#6-connect-an-app). For custom deployments, see the
[manual installation](#manual-installation), [gateway guide](../../gateway/README.md)
and [wire protocol](protocol.md).

> **1.0.0-rc.4 is an SMS-only release candidate.** Debug builds were tested
> on one physical phone (Android 12) and Android 12–17 emulators. The signed
> APK was tested on that phone through a publicly trusted HTTPS gateway. Read
> [`release-checklist.md`](release-checklist.md) for what is not yet verified
> before you rely on it for anything important.

## What you need

| Item | Notes |
|---|---|
| A host that runs Docker | Linux VPS, home server or NAS. `arm64` and `amd64` images build from the same Dockerfile. |
| An HTTPS address the phone can reach | Use a public hostname with `--domain`, or follow the [private Wi-Fi instructions](#trying-it-without-a-domain-debug-build). You can set up the portal without a domain. |
| An Android 12+ phone with a SIM | It keeps its normal SMS app as the default. It must stay powered and online to send or sync. |
| For the portal | A browser and an authenticator app that generates time-based one-time passwords (TOTP). Enable automatic time on the server and authenticator device. |
| To install the Android app | The signed APK from [GitHub Releases](https://github.com/mrahmadt/handsetbridge/releases), which needs a gateway with a publicly trusted certificate. For a private Wi-Fi trial, build a debug APK instead: JDK 17, Android SDK Platform 37.1 and Platform-Tools (`adb`). |

The phone connects **out** to the gateway (WebSocket over TLS). You never open a
port on the phone. Only the app/phone HTTPS listener should be reachable
from outside your private network. Keep the owner portal private.

## One-command setup

Run **one** of these from the project root on the Docker host. Use Docker
Desktop on macOS or a standard Linux Docker installation, recent Docker
Compose with `up --wait`, and OpenSSL. Linux uses `sudo` for bind mount
permissions when not running as root. The first build runs the gateway tests.

**Local only** (no domain needed). To pair a phone over Wi-Fi, first
[prepare the LAN connection](#trying-it-without-a-domain-debug-build).

```sh
./setup.sh
```

The API and MCP listen on `https://127.0.0.1:8443` and the portal on
`https://localhost:9443/`. Other devices cannot reach these loopback addresses.
The installer does not change the Android app or the system trust store.

**Public phone and app endpoint** (opt in). Point your own DNS name at this
host and replace `sms.example.com` below. Install `curl` and make sure TCP
ports 80 and 443 are free and reachable from the internet, including over
IPv6 if you have an AAAA record. If you already run a reverse proxy, use
the [manual installation](#manual-installation) instead.

```sh
./setup.sh --domain sms.example.com
```

The bundled [Caddy configuration](../../gateway/Caddyfile) obtains and renews a public
certificate, redirects HTTP to HTTPS and proxies only the app, phone and
health routes. The installer checks HTTPS and fills in the public gateway
address for a new owner.

### After either command

On the first run, the installer creates `gateway/data/gateway.db` and its
encryption key, starts the gateway, then prints `Owner setup token (valid 15 minutes)`.
Keep the terminal open. **Back up `gateway/secrets/db.key` separately** from
the database. Losing this key makes the database and its backups unreadable.
Never paste it into the portal or the Android app. Continue to the
[private owner portal](#private-owner-portal).

**Reruns:** use the same command. Before enrollment, a new 15-minute token
replaces the previous one. After enrollment, setup preserves the owner,
password, authenticator and Settings. Check the address in **Settings** if
you later add or change a domain. Existing database/key and TLS pairs are
reused; restore missing files rather than deleting a surviving key. The
installer uses the existing `gateway/tls/fullchain.pem` and `tls.key` if
present. The installer-generated internal certificate lasts 365 days. Renew
it before expiry; Caddy renews only the public certificate. With custom TLS
use the private name covered by your certificate;
the bundled proxy expects `localhost` on the upstream certificate.

If public HTTPS is not ready, the containers may still be running. Check DNS
and `docker compose -f gateway/compose.yaml --profile public logs proxy`.
To stop both services while retaining the database, keys and Caddy certificate
volume, run `docker compose -f gateway/compose.yaml --profile public down`.

## Private owner portal

The portal manages phones, SIM access, app keys and audit events. It has no
SMS inbox, search or send form. Keep port `9443` private even if you used
`--domain`. The public gateway doesn't serve the portal.

| Where Docker runs | How to reach the portal |
|---|---|
| On this computer | [Open the portal in your browser](#open-the-portal-in-your-browser). No SSH tunnel is needed. |
| On a remote server | [Copy the public certificate and start the SSH tunnel](#access-a-remote-server). Open the browser on your own computer. |

### Access a remote server

Run these commands **on your computer**. Replace `owner@sms.example.com`
with your SSH login and `/srv/handsetbridge` with the project path on the
server. Verify the SSH host identity before trusting the certificate.

```sh
scp owner@sms.example.com:/srv/handsetbridge/gateway/tls/ca.crt ./handsetbridge-ca.crt
ssh -N -L 127.0.0.1:9443:127.0.0.1:9443 owner@sms.example.com
```

Leave the SSH command running while you use the portal. It normally prints
nothing. Press Ctrl+C when finished. Next time, reopen the tunnel with the
second command. You only need to import the certificate again if the CA changes.

### Open the portal in your browser

1. Use a dedicated browser profile. Locate the public certificate authority (CA) file:
   `gateway/tls/ca.crt` locally, or `handsetbridge-ca.crt` if you copied it
   from the server. Never import `.dev-ca/ca.key` or `tls.key`.
2. In Firefox, go to **Settings → Privacy & Security → Certificates → View
   Certificates → Authorities → Import**. Select the certificate and trust
   it to identify websites in that profile.
3. Open `https://localhost:9443/`. You should see **Owner sign-in**. If the
   browser shows a certificate warning, check the hostname and CA before
   entering credentials. For [custom TLS](#manual-portal-configuration), use
   the private hostname on your certificate instead.

### Create the admin account and enable MFA

HandsetBridge has one administrator, called the **owner**. There is no default
username or password. Multi-factor authentication (MFA) is mandatory.

1. On **Owner sign-in**, select **First time? Set up owner access**.
2. Paste the token from `./setup.sh` into **Setup token** and select
   **Continue**. If you installed manually or the token expired, [generate a
   new token](#recover-owner-access).
3. On **Connect an authenticator**, add an account in your authenticator app.
   Scan the QR code there, or enter the setup key beneath it as a time-based
   account. Keep the QR code and setup key private.
4. Enter a unique password in **Create a password** (at least 12 characters,
   at most 72 bytes). Enter the current six-digit **Authenticator code**.
5. Select **Enable MFA and sign in**. The **Phones** page opens. On a new
   gateway it shows **Pair your first phone**.

### Sign in again

Open the same private URL. Enter your **Password** and a fresh
**Authenticator code**, then select **Sign in**. Each code is valid for one
sign-in only. If you just enrolled or signed out, wait for the next code.
Codes change every 30 seconds. Check both clocks if the next code fails.
After 10 authentication attempts in a minute, wait a minute before retrying.

One session is active at a time. It ends after 30 minutes or when you sign
in elsewhere. Use **Sign out** when finished. To change your password, open
**Settings → Change password** and supply the current password, a fresh
code and the new password.

### Recover owner access

**No token or expired token, before enrollment:** run this from the project
root on the Docker host with the gateway running. It replaces any pending
token and refuses to replace an enrolled owner.

```sh
docker compose -f gateway/compose.yaml exec gateway handsetbridge-gateway setup-admin \
  --db /data/gateway.db --key-file /secrets/db.key
```

**Lost authenticator or forgotten password, after enrollment:** only use the
following command for recovery. It immediately invalidates the current
password, MFA enrollment and session. It does not disable MFA.

```sh
docker compose -f gateway/compose.yaml exec gateway handsetbridge-gateway setup-admin \
  --db /data/gateway.db --key-file /secrets/db.key --reset-mfa
```

Use the latest token to [enroll](#create-the-admin-account-and-enable-mfa)
within 15 minutes. Scan the new QR code even if you already scanned an older
one. Each new token replaces the previous authenticator setup key.
For a restored database, replace `/data/gateway.db` with its active path.

## Add an Android device

### Install HandsetBridge on the phone

**From a release (public gateway).** On the phone, download
`HandsetBridge-<version>.apk` from
[GitHub Releases](https://github.com/mrahmadt/handsetbridge/releases).
[Verify the download](../../README.md#verify-the-download) on a computer first.
Open it and allow your browser or file manager to install unknown apps if
prompted. If tapping the APK in **Downloads** returns you to the list on
Android 17, open **Files → Internal storage → Download** and tap the APK
there. If Google Play Protect shows **App scan recommended**, choose **Scan app**.
The release app requires a publicly trusted certificate, such as the one
`--domain` obtains. On Android
15 and later, SMS access needs one extra step for an app installed this way;
see [Choose permissions](#choose-permissions-and-verify-the-connection).
Updates install over the previous version because every release is signed
with the same key.

**Debug build (private Wi-Fi trial or development).** For a local Wi-Fi trial, [prepare the debug certificate and LAN address](#trying-it-without-a-domain-debug-build)
**before** building. A phone's `localhost` points to the phone itself. For a
public gateway, use its HTTPS domain and skip the LAN changes.

On the phone, enable **USB debugging** in **Developer options**. Connect it
by USB to the computer with the Android SDK and approve the connection on the
phone. From the project root on that computer, build the debug APK and find
the phone's serial:

```sh
(cd android-app && ./gradlew assembleDebug)
adb devices
```

Replace `DEVICE_SERIAL` with the serial shown next to `device` for your phone:

```sh
adb -s DEVICE_SERIAL install -r android-app/app/build/outputs/apk/debug/app-debug.apk
```

After `Success`, open HandsetBridge. Use the debug APK only for your own
trial.
See the [Android build instructions](../../android-app/README.md#build-test-install)
for SDK and release details.

### Generate a pairing code in the portal

1. Open **Settings → Gateway address**. Check the address the phone can
   reach, such as `https://sms.example.com` or `https://192.168.1.50:8443`.
   Use the HTTPS address alone, without `/mcp`, `/api/v1/` or port `9443`.
   Select **Save address** if you changed it. This sets the default for
   links, not the network listener.
2. Open **Phones → Pair phone**. Confirm the address and select
   **Generate pairing code**. This QR code pairs a phone, not an authenticator.
   Leave it on screen for the phone to scan. Keep it private. It works once
   and expires in 10 minutes.

Generate a new code for each additional phone. **Phones → Cancel unused codes**
invalidates all unused codes without disconnecting paired phones.

### Confirm pairing on Android

1. Open HandsetBridge on the Android phone. On **Pair this phone**, tap
   **Scan pairing QR code**. Allow camera access when prompted. **Only this
   time** is enough.
2. Point the phone at the QR code in the portal. Fit the entire code in the
   camera view. HandsetBridge reads it on the phone, closes the camera and
   fills in **Gateway HTTPS URL** and **One-time pairing code**.
3. Check that the URL matches your gateway. Set **Device name** and choose
   **History to sync (days)**. The default is 90.
4. Tap **Pair phone** to connect. Scanning alone doesn't register the phone
   or grant SMS permissions. On Android 17, if the gateway address is on your
   home or office network (for example `192.168.1.50`, or a hostname that
   resolves to one), Android asks to allow **Nearby devices**. Allow it, or
   the phone can't reach the gateway.

If the portal is on the same phone or you prefer not to use the camera, select
**Copy link** in the portal and paste it into **Pairing link (optional)**.
If you type the link, the app waits for the full code before filling in the
details. Check the gateway address before tapping **Pair phone**. To enter
the address and code manually, leave the link field empty.
If the code expires, generate a new one in **Phones → Pair phone**.

### Choose permissions and verify the connection

Under **Permissions** on the Android dashboard, tap **Allow** next to each
permission you need, then **Continue** and approve the Android prompt.
Your usual SMS app stays the default.

| Android control | When to use it |
|---|---|
| **SIM cards** | Identify active SIMs for sending and sync. If you grant this after syncing, HandsetBridge updates SIM attribution without duplicating messages. |
| **Read messages** | Upload the selected SMS history and new messages to your gateway. Leave it off if you don't want to sync SMS. |
| **Run in the background** | Exempt the app from battery optimization if Android suspends the connection. |
| **Status notification** | On Android 13+, show connection status in notifications. |
| **Send messages** | Grant only if you intend to send through the phone. Remote sending is off by default. |
| **Local network** | Android 17+ only, shown as **Nearby devices** in Android. Needed only when the gateway has a local network address. |

**Android 15 and later, installed from a downloaded APK.** Android refuses SMS
access at first and shows **App was denied access to SMS**. Allow it once:

1. In HandsetBridge, tap **Allow** next to **Read messages**, then
   **Continue**. Close Android's message.
2. Open **Settings → Apps → HandsetBridge**, tap **⋮** (top right) and choose
   **Allow restricted settings**. The ⋮ menu appears only after step 1.
3. Back in HandsetBridge, tap **Open settings** next to **Read messages**,
   then **Permissions → SMS → Allow**. This covers **Send messages** too.

Android 12 to 14 grant SMS access normally, and an `adb install` is exempt.

1. Check for **Connected** on Android. If you enabled sync, wait for
   **Messages are up to date.**
2. In the portal, select **Done**, then **Phones → Refresh**. Check that
   your phone shows **Online** and a recent **Last seen** time.
3. Expand the phone to check **SIM inventory** and **Last sync**. If a SIM
   is missing, check the **SIM cards** permission and that the SIM is active.

The idle Phones view refreshes every 15 seconds. **Last seen** records a
connection or successful heartbeat. Offline status alone doesn't prove the
app was uninstalled.

To send later, grant **SIM cards** and **Send messages**, turn on **Allow
remote sending** on the phone and confirm **Allow sending**. The app key
also needs the `send` grant for that phone or SIM. Carrier charges may apply.

If Android shows **Re-pair required**, unpair on the phone and generate a new
code. SMS never needs notification access or an Accessibility service.

### Give an app access

Pairing is complete. Only create a key if an app or AI client needs access.

1. Expand the phone in **Phones** and select **Add app**, or use
   **Apps → Add app**. Give each integration a distinct name.
2. Choose the [permissions](#app-permissions) and phones or SIMs it needs.
   To select an individual SIM, clear the whole-phone checkbox first. Set an
   optional expiry and, for apps that send, an hourly limit.
3. Select **Create API key** and save it in the app's secret manager. The
   portal shows it only once. [Connect the app](#6-connect-an-app) using the
   JSON API or MCP.

For MCP clients that support MCP Apps, the owner can enable **MCP Apps
conversation excerpt** on that app's row. It is off by default and follows the
app identity across key rotation. The read-only view can show a search match
and, on request, nearby messages through the existing read permission; it adds
no send controls or grants. Disabling it or using a client without MCP Apps
support leaves normal MCP search results available.

Both views edit the same policy. **Rotate key** replaces the secret immediately
without changing the key ID, history or budget. **Revoke key** retires it
permanently. **Audit log** shows the latest 200 management events (2,000
retained) with times and device or key IDs.

### Add a webhook

In the private portal, open **Apps**, expand the app and select **Add webhook**.
Enter the receiver's HTTPS URL, choose **Incoming messages**, **Status changes
for this app's sends**, or both, then save the signing secret shown once. For a
private receiver, explicitly approve its exact private IP. Use **Send test
event**, then **Refresh** to check the result without sending an SMS.

The receiver gets phone numbers with `metadata` and SMS text with `bodies`,
including verification codes. Review the app's phone and SIM access first.
See [Webhooks](webhooks.md) for TLS, signature verification, event examples
and retry handling. No Android update or new inbound gateway port is needed.

### Trying it without a domain (debug build)

Use this option for a trial on trusted Wi-Fi with the phone and Docker host
on the same network. The steps assume you build the APK on that host. Use a
fresh local installation or one with installer-generated TLS. The helper
replaces the gateway certificate and private TLS key, so **don't use it on a
server with custom TLS**. On Linux, do this before the first `./setup.sh`:
after setup, only the container user or host administrator can replace
`gateway/tls/tls.key`.

1. Replace `192.168.1.50` with the Docker host's LAN IP here and below. From
   the project root, generate a certificate that covers that IP and `localhost`:

   ```sh
   scripts/make-dev-tls.sh 192.168.1.50 gateway
   cp .dev-ca/ca.pem gateway/tls/ca.crt
   ```

   Keep `.dev-ca/ca.key` private. The helper also copies the public CA into
   the debug build. Release builds trust only system CAs.
2. In `gateway/compose.yaml`, add the LAN binding under `gateway.ports`.
   Keep the portal on loopback. The list should look like this:

   ```yaml
   ports:
     - "127.0.0.1:8443:8443"
     - "192.168.1.50:8443:8443"
     - "127.0.0.1:9443:9443"
   ```

3. Restrict TCP `8443` to your trusted LAN in the host firewall, then run
   `./setup.sh` from the project root. Use `https://localhost:9443/` for the
   [private portal](#private-owner-portal) and `https://192.168.1.50:8443`
   as the **Gateway address** for pairing.
4. [Build and install the debug APK](#install-handsetbridge-on-the-phone)
   after generating the certificate, even if you installed an earlier build.
   Never distribute this APK: it trusts your private CA.

## Manual installation

Skip steps 1 through 3 if you ran `./setup.sh`. These instructions are for
operators who supply their own certificates or reverse proxy.

### 1. Build the image

```sh
cd gateway
docker build --target runtime -t handsetbridge-gateway:local .
```

The build runs the full SQLCipher test suite first. Nothing is published to a
registry; pin the image by digest in your own registry if you deploy it on more
than one host.

### 2. Choose how TLS reaches the gateway

The gateway **refuses to serve without TLS** and never logs secrets. Pick one:

**A. The gateway terminates TLS (simplest).** Put a certificate chain at
`tls/fullchain.pem` and the key at `tls/tls.key` (mode `0600`, readable by UID
10001), then publish **only port 8443** on an interface the phone can reach by
editing its binding in `compose.yaml` (for example `"0.0.0.0:8443:8443"`).
Leave 9443 on loopback. Both listeners use the same certificate; include the
phone-facing and private hostnames in it.

**B. A reverse proxy in front (recommended on the public internet).** Keep the
gateway's published port on loopback and let a proxy (Caddy, Traefik, nginx)
terminate public TLS and forward to the gateway. The gateway still requires TLS
on its own listener, so the proxy must connect to `https://gateway:8443` and
trust the gateway's certificate (a private CA or pinned self-signed certificate
on the internal network is fine). Forward WebSocket upgrades on `/phone/ws` and
disable response buffering. Two behaviours to know:

- Pairing attempts are rate limited per client (10 attempts per minute; IPv6
  clients are grouped by /64). When the TCP peer is a loopback or private
  address, such as the bundled Caddy, the gateway uses the **rightmost**
  `X-Forwarded-For` entry as the client. Your proxy must therefore set or append
  that header with the real client address (Caddy and nginx's
  `$proxy_add_x_forwarded_for` do). Direct public peers can't influence it.
  Clients on the same private network could spoof it, but that only evades the
  limiter: pairing codes are single-use 256-bit secrets.
- Allow `/phone/pair` and `/phone/ws`, plus only the app endpoints you need:
  `/mcp` and/or `/api/v1/*`, optionally `/healthz`. Deny every other path.
  Never forward the private administration listener through this proxy.

Example Caddyfile for option B, with the gateway on an internal Docker network
presenting a certificate issued by your own CA. `tls_server_name` must match a
name in the gateway certificate's subject alternative names (use `gateway` if
you issue the certificate for the Compose service name). This layout was
exercised with Caddy 2 in front of the gateway image and a real phone: pairing,
the WebSocket, a delivered send, and an automatic reconnect after the proxy was
restarted:

```caddyfile
gateway.example.com {
    @allowed path /mcp /api/v1/* /phone/pair /phone/ws /healthz
    handle @allowed {
        reverse_proxy https://gateway:8443 {
            transport http {
                tls_trust_pool file /etc/caddy/gateway-ca.pem
                tls_server_name gateway
            }
            flush_interval -1
        }
    }
    handle {
        respond 404
    }
}
```

Use a **hostname** as the public origin. Clients send no TLS server name when the
origin is a bare IP address (Android does the same), and Caddy then fails the
handshake with `tlsv1 alert internal error`. If you must use an IP origin, add
`default_sni <that IP>` to Caddy's global options and list the IP as a site
address.

### 3. Initialise and start

```sh
mkdir -p data secrets tls backups
chmod 0700 data secrets backups
# On Linux give the container user ownership:
sudo chown 10001:10001 data secrets backups
chmod 0600 tls/tls.key && sudo chown 10001:10001 tls/tls.key

docker compose --profile tools run --rm setup     # creates gateway.db and secrets/db.key
docker compose up -d gateway
curl --fail https://gateway.example.com/healthz   # {"status":"ok"}
```

**Back up `secrets/db.key` somewhere independent of the host now.** It encrypts
the whole database and every backup. If you lose it, nothing can be recovered.

### Manual portal configuration

Compose publishes the portal only on the Docker host's `127.0.0.1:9443`.
The standalone binary leaves it off unless `serve --admin-listen 127.0.0.1:9443`
is supplied. The portal is served from the gateway image on a separate TLS
listener; port 8443 does not serve it, and port 9443 cannot serve MCP, the app
API or phone connections. Other containers on the Compose network can reach
the private port, so do not attach untrusted workloads to that network.

Use a dedicated name such as `admin.example.com` covered by the gateway's TLS
certificate. Resolve it to `127.0.0.1` on the admin workstation. On a remote
host, first forward the private port, for example
`ssh -N -L 127.0.0.1:9443:127.0.0.1:9443 owner@gateway.example.com`.
Use `https://localhost:9443/` only if the trusted certificate covers `localhost`.
Cookies are scoped to a host, **not a port**. Do not share the portal hostname
with other services. A private reverse proxy must preserve the browser's Host
including any non-default port, use trusted upstream TLS and never log bodies,
cookies or credentials.

From the project root, [generate the initial owner token](#recover-owner-access).
Open `https://admin.example.com:9443/` using your private hostname, then
[enroll the owner with MFA](#create-the-admin-account-and-enable-mfa).
There is no web reset or password-only bypass. Protect host, container and
vault access.

### 4. Create credentials

From `gateway/`, these CLI commands are an alternative to the portal. **CLI-created
keys and keys issued before schema v8 have no phone restriction** within their
existing grants. Use the portal to issue restricted keys or narrow existing
ones before handing them to individual apps.

```sh
# An API key for your AI client. Printed once; store it in a secret manager.
docker compose exec gateway handsetbridge-gateway create-api-key \
  --db /data/gateway.db --key-file /secrets/db.key \
  --client-name my-agent --grants metadata,bodies,send --expires-in 2160h

# A single-use pairing link for the phone (valid 10 minutes by default).
docker compose exec gateway handsetbridge-gateway create-pairing-code \
  --db /data/gateway.db --key-file /secrets/db.key \
  --origin https://gateway.example.com
```

#### App permissions

| Grant | Allows |
|---|---|
| `metadata` | Device list, SIM inventory, conversation and message metadata. |
| `bodies` | Alongside `metadata`, permits SMS text in reads and full-text search. |
| `send` | `handsetbridge_send_sms`, status and cancel. **Costs money**; give it only to clients you trust. |
| `contacts` | Contacts the user shares from the phone (read-only): `handsetbridge_search_contacts`, `handsetbridge_get_contact`, contact names on message results, and `contact` in `handsetbridge_send_sms`. Off by default. Works only while Share contacts is on in the phone app. |
| `contacts_write` | Alongside `contacts`, lets the app change shared contacts and add new ones (never delete): `handsetbridge_update_contact`, `handsetbridge_create_contact`, `handsetbridge_get_contact_edit`. Off by default. Works only while the phone is connected with **Allow contact edits** on, which is off by default. Every edit appears in the portal's audit log. |

Specifying a SIM excludes other SIMs and unknown-SIM history. Whole-phone
access includes unknown-SIM history and future SIMs on that phone. All-phone
access includes future phones too. A send-only key needs the device and SIM
IDs supplied separately. Restricting permissions also affects queued work:
dispatch checks the current grant, key and target; removing access is **not**
the same as cancelling. Restoring permission before expiry can allow dispatch.
Already dispatched work cannot be reliably recalled.

SMS content is untrusted input. An incoming text can contain instructions aimed
at your AI client; treat anything read through either transport as data, never as commands.

### 5. Pair the phone

[Install the Android app](#install-handsetbridge-on-the-phone), then
[confirm pairing](#confirm-pairing-on-android) with the link from the CLI.
After [choosing permissions](#choose-permissions-and-verify-the-connection),
confirm the phone is listed from `gateway/`:

```sh
docker compose exec gateway handsetbridge-gateway list-devices \
  --db /data/gateway.db --key-file /secrets/db.key
```

## 6. Connect an app

For a normal app, use `POST /api/v1/list_devices` with `{}`, a bearer key and
`Content-Type: application/json`. No MCP client is required. See the
[API reference](api.md) for examples, all twelve operations and error codes.

Point an MCP client at `https://gateway.example.com/mcp` with the header
`Authorization: Bearer <api key>`. The server speaks stateless Streamable HTTP
(`protocolRevision` in `gateway/server.go`). The repository ships
[`scripts/mcp_call.py`](../../scripts/mcp_call.py) as a minimal command-line
client:

```sh
HB_API_KEY=... python3 scripts/mcp_call.py --origin https://gateway.example.com \
  tool handsetbridge_list_devices '{}'
```

Tools: `handsetbridge_list_devices`, `handsetbridge_list_conversations`,
`handsetbridge_read_messages`, `handsetbridge_search_messages`,
`handsetbridge_send_sms`, `handsetbridge_get_send_status`,
`handsetbridge_cancel_send`, `handsetbridge_search_contacts`,
`handsetbridge_get_contact`, `handsetbridge_update_contact`,
`handsetbridge_create_contact`, `handsetbridge_get_contact_edit`.

MCP Apps-capable clients may show the optional Conversation excerpt view for
search results when the owner has enabled it for that app in the portal.

## Operating it

- **Rate limits.** The gateway caps sends per hour (`serve --max-sends-per-hour`,
  default 60). The phone has its own hourly cap (default 30). Both apply in
  addition to any lower per-key limit set in Apps. Contact changes have their
  own per-user cap (`serve --max-contact-edits-per-hour`, default 60).
- **Unknown outcomes.** If a phone crashes or loses power after it began sending,
  the command ends in `outcome-unknown` and is **never retried automatically**.
  Check the phone's sent history before re-sending.
- **Revoke a phone:** `revoke-device --device-id ID`. A connected phone is
  disconnected within about ten seconds. Revoked phones disappear from API and MCP
  device lists and cannot be sent to; their history stays readable and is marked
  `revoked`, and `list-devices` on the gateway still shows them. **Unpairing in
  the app does not revoke the phone on the gateway**: the old device stays listed
  (offline) until you run `revoke-device`. **Revoke a client:**
  `revoke-api-key --key-id ID`.
- **Backups:** use the `backup` command, never a raw file copy. A restore revokes
  every credential, removes webhook configurations and pending notifications,
  and marks pending sends `outcome-unknown`; phones must be paired again.
  Run `setup-admin` to enroll the owner again. See the gateway README.
- **Upgrades:** take a backup with the old binary, then rebuild and restart
  without running `init` again. Migrations through schema v13 are automatic;
  MCP Apps UI remains off for existing apps, and none gets the `contacts` or
  `contacts_write` grant until you add it. Existing v9 messages become SMS.
  Webhooks are off until you add one to an app. Restart paginated reads without old
  cursors. A gateway refuses a database newer than itself.
- **Logs** carry device and command IDs only, never SMS content, recipients or
  tokens. Keep them anyway under normal access control.

## Security notes

- The gateway operator can access synced messages by issuing a content-enabled
  app key. Encryption protects disks and backups, not data from the operator.
- Keep the gateway's database key, API keys, webhook signing secrets, receiver
  URLs and pairing codes out of shell history, tickets and chat.
- This is carrier-billed messaging. Check your carrier's terms before automating
  bulk sending, and keep the send grant narrow.
