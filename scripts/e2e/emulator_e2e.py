#!/usr/bin/env python3
"""End-to-end HandsetBridge test on a disposable Android emulator.

For one Android system image this script:

1. creates a private test CA and a gateway certificate for 10.0.2.2,
2. builds a debug APK that trusts only that CA (in a scratch copy),
3. runs the gateway image in Docker with a fresh encrypted database,
4. creates and boots a throwaway AVD, installs the APK and pairs it via
   the handsetbridge://pair deep link,
5. checks history sync, inbound SMS, sending (single and multipart, to the
   emulator's own number), idempotency, queued sends, and recovery after a
   gateway restart, an app process kill, network loss and a reboot,
6. deletes the AVD, container and scratch secrets (unless --keep).

The emulator's modem is simulated: no real SMS is sent and nothing costs money.
No physical device is touched; every adb call names the emulator serial.

    scripts/e2e/emulator_e2e.py --image 'system-images;android-34;default;arm64-v8a'

Requirements: Docker, JDK 17, Android SDK (emulator, platform-tools,
cmdline-tools) with the system image installed, openssl, and a gateway image
(docker build --target runtime -t handsetbridge-gateway:local gateway).
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid
import xml.etree.ElementTree as ET
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = "io.github.mrahmadt.handsetbridge"
PERMISSIONS = [
    "android.permission.READ_SMS",
    "android.permission.SEND_SMS",
    "android.permission.READ_PHONE_STATE",
]
TERMINAL = {"submitted", "delivered", "failed", "outcome-unknown", "cancelled", "expired"}


class Failure(Exception):
    pass


class Fatal(Failure):
    """Stops wait_for immediately instead of polling until the timeout."""


def log(message: str) -> None:
    print(f"[{time.strftime('%H:%M:%S')}] {message}", flush=True)


def run(cmd: list[str], *, check: bool = True, timeout: float = 600, env: dict | None = None,
        cwd: Path | None = None) -> str:
    result = subprocess.run(cmd, text=True, timeout=timeout, env=env, cwd=cwd,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if check and result.returncode != 0:
        raise Failure(f"command failed ({result.returncode}): {' '.join(cmd)}\n{result.stdout[-2000:]}")
    return result.stdout


def wait_for(what: str, predicate, timeout: float, interval: float = 2.0):
    deadline = time.monotonic() + timeout
    last_error = None
    while time.monotonic() < deadline:
        try:
            value = predicate()
            if value:
                return value
        except Fatal:
            raise
        except Exception as error:  # noqa: BLE001 - keep polling, report the last error
            last_error = error
        time.sleep(interval)
    suffix = f" (last error: {last_error})" if last_error else ""
    raise Failure(f"timed out after {timeout:.0f}s waiting for {what}{suffix}")


class Sdk:
    def __init__(self, root: Path):
        self.root = root
        self.adb = str(root / "platform-tools" / "adb")
        self.emulator = str(root / "emulator" / "emulator")
        self.avdmanager = str(root / "cmdline-tools" / "latest" / "bin" / "avdmanager")


class Device:
    def __init__(self, sdk: Sdk, port: int):
        self.sdk = sdk
        self.port = port
        self.serial = f"emulator-{port}"
        self.number = f"1555521{port}"

    def adb(self, *args: str, check: bool = True, timeout: float = 120) -> str:
        return run([self.sdk.adb, "-s", self.serial, *args], check=check, timeout=timeout)

    def shell(self, command: str, check: bool = True, timeout: float = 120) -> str:
        return self.adb("shell", command, check=check, timeout=timeout)

    def booted(self) -> bool:
        return self.shell("getprop sys.boot_completed", check=False, timeout=15).strip() == "1"

    def wait_boot(self, timeout: float) -> None:
        self.adb("wait-for-device", timeout=timeout)
        wait_for("boot", self.booted, timeout, 3)
        self.shell("input keyevent 82", check=False)
        self.shell("svc power stayon true", check=False)
        self.shell("settings put global window_animation_scale 0; settings put global transition_animation_scale 0;"
                   " settings put global animator_duration_scale 0", check=False)

    def sdk_int(self) -> int:
        return int(self.shell("getprop ro.build.version.sdk").strip())

    def release(self) -> str:
        return self.shell("getprop ro.build.version.release").strip()

    def inject_sms(self, sender: str, text: str) -> None:
        self.adb("emu", "sms", "send", sender, text)

    def app_pid(self) -> str:
        return self.shell(f"pidof {PACKAGE}", check=False).strip()

    def ui_nodes(self) -> list[ET.Element]:
        self.shell("uiautomator dump /sdcard/hb-ui.xml", check=False, timeout=60)
        xml = self.shell("cat /sdcard/hb-ui.xml", check=False)
        start = xml.find("<?xml")
        if start < 0:
            return []
        return list(ET.fromstring(xml[start:].strip()).iter("node"))

    def tap_text(self, text: str, timeout: float = 60, scroll: bool = True) -> None:
        def attempt():
            for node in self.ui_nodes():
                if node.get("text", "") == text:
                    x1, y1, x2, y2 = map(int, re.findall(r"\d+", node.get("bounds", ""))[:4])
                    self.shell(f"input tap {(x1 + x2) // 2} {(y1 + y2) // 2}")
                    return True
            if scroll:
                self.shell("input swipe 540 1700 540 900 400", check=False)
            return False
        wait_for(f"UI text {text!r}", attempt, timeout, 1.5)


class Gateway:
    def __init__(self, image: str, work: Path, port: int, name: str):
        self.image = image
        self.work = work
        self.port = port
        self.name = name
        self.api_key = ""
        self.context: ssl.SSLContext | None = None

    def volumes(self) -> list[str]:
        # Docker Desktop maps host file ownership; on Linux run as the host user so the
        # owner-only key files stay readable without chown.
        user = ["--user", f"{os.getuid()}:{os.getgid()}"] if sys.platform.startswith("linux") else []
        return [*user, "-v", f"{self.work / 'data'}:/data", "-v", f"{self.work / 'secrets'}:/secrets",
                "-v", f"{self.work / 'tls'}:/tls:ro"]

    def cli(self, *args: str) -> str:
        return run(["docker", "run", "--rm", "--network", "none", *self.volumes(), self.image, *args])

    def initialize(self) -> None:
        self.context = ssl.create_default_context(cafile=str(self.work / "ca" / "ca.pem"))
        (self.work / "data").mkdir(exist_ok=True)
        (self.work / "secrets").mkdir(exist_ok=True)
        self.cli("init", "--db", "/data/gateway.db", "--key-file", "/secrets/db.key")
        out = self.cli("create-api-key", "--db", "/data/gateway.db", "--key-file", "/secrets/db.key",
                       "--client-name", "emulator-e2e", "--grants", "metadata,bodies,send", "--expires-in", "24h")
        self.api_key = re.search(r"API key \(shown once\): (\S+)", out).group(1)

    def pairing_link(self) -> str:
        out = self.cli("create-pairing-code", "--db", "/data/gateway.db", "--key-file", "/secrets/db.key",
                       "--origin", f"https://10.0.2.2:{self.port}")
        return re.search(r"Pairing link: (\S+)", out).group(1)

    def start(self) -> None:
        run(["docker", "rm", "-f", self.name], check=False)
        run(["docker", "run", "-d", "--name", self.name, "--read-only",
             "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m", "--cap-drop", "ALL",
             "--security-opt", "no-new-privileges:true", "--init",
             "-p", f"127.0.0.1:{self.port}:8443", *self.volumes(), self.image,
             "serve", "--db", "/data/gateway.db", "--key-file", "/secrets/db.key",
             "--tls-cert", "/tls/fullchain.pem", "--tls-key", "/tls/tls.key", "--listen", "0.0.0.0:8443"])
        wait_for("gateway health", self.health, 60, 1)

    def health(self) -> bool:
        url = f"https://127.0.0.1:{self.port}/healthz"
        with urllib.request.urlopen(url, context=self.context, timeout=5) as response:
            return response.status == 200

    def restart(self) -> None:
        run(["docker", "restart", "-t", "10", self.name])
        wait_for("gateway health after restart", self.health, 60, 1)

    def logs(self) -> str:
        return run(["docker", "logs", self.name], check=False)

    def stop(self) -> None:
        run(["docker", "rm", "-f", self.name], check=False)

    def api(self, operation: str, body: dict) -> dict:
        request = urllib.request.Request(
            f"https://127.0.0.1:{self.port}/api/v1/{operation}", data=json.dumps(body).encode(), method="POST",
            headers={"Authorization": f"Bearer {self.api_key}", "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(request, context=self.context, timeout=30) as response:
                return json.load(response)
        except urllib.error.HTTPError as error:
            raise Failure(f"{operation} -> HTTP {error.code}: {error.read().decode()[:500]}") from None

    def device(self) -> dict | None:
        items = self.api("list_devices", {})["items"]
        return items[0] if items else None

    def online(self) -> bool:
        device = self.device()
        return bool(device and device["online"])

    def find(self, text: str, direction: str) -> list[dict]:
        return self.api("search_messages", {"query": text, "direction": direction})["items"]

    def status(self, command_id: str) -> dict:
        return self.api("get_send_status", {"command_id": command_id})

    def wait_status(self, command_id: str, states: set[str], timeout: float) -> dict:
        return wait_for(f"send in {sorted(states)}",
                        lambda: (lambda c: c if c["state"] in states else None)(self.status(command_id)),
                        timeout, 2)


class Harness:
    def __init__(self, args: argparse.Namespace):
        self.args = args
        self.sdk = Sdk(Path(args.sdk))
        self.work = Path(args.work).resolve() if args.work else Path(tempfile.mkdtemp(prefix="hb-e2e-"))
        self.work.mkdir(parents=True, exist_ok=True)
        level = re.search(r"android-([0-9.]+)", args.image).group(1).replace(".", "_")
        self.avd = args.avd or f"hb-e2e-api{level}"
        self.device = Device(self.sdk, args.emulator_port)
        self.gateway = Gateway(args.gateway_image, self.work, args.gateway_port, f"hb-e2e-gw-{args.emulator_port}")
        self.emulator_process: subprocess.Popen | None = None
        self.results: list[dict] = []
        self.ids: dict[str, str] = {}
        self.env = dict(os.environ, **({"JAVA_HOME": args.java_home} if args.java_home else {}))

    # ---- setup -------------------------------------------------------------------------------
    def make_tls(self) -> None:
        env = dict(os.environ, HB_DEV_CA_DIR=str(self.work / "ca"), HB_TLS_DIR=str(self.work / "tls"),
                   HB_APP_CA_OUT=str(self.work / "app-ca.crt"))
        run(["sh", str(ROOT / "scripts" / "make-dev-tls.sh"), "10.0.2.2"], env=env)

    def build_apk(self) -> Path:
        if self.args.apk:
            return Path(self.args.apk)
        src = self.work / "android-app"
        files = run(["git", "-C", str(ROOT), "ls-files", "--cached", "--others", "--exclude-standard", "android-app"])
        for rel in files.splitlines():
            if (ROOT / rel).is_file():
                target = self.work / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(ROOT / rel, target)
        ca_target = src / "app" / "src" / "devCa" / "res" / "raw" / "handsetbridge_dev_ca.crt"
        ca_target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(self.work / "app-ca.crt", ca_target)
        (src / "local.properties").write_text(f"sdk.dir={self.sdk.root}\n")
        log("building debug APK in a scratch copy that trusts only the test CA")
        run(["./gradlew", "-q", "--console=plain", ":app:assembleDebug"], cwd=src, env=self.env, timeout=1800)
        return src / "app" / "build" / "outputs" / "apk" / "debug" / "app-debug.apk"

    def create_avd(self) -> None:
        log(f"creating AVD {self.avd} from {self.args.image}")
        subprocess.run([self.sdk.avdmanager, "create", "avd", "-n", self.avd, "-k", self.args.image,
                        "-d", self.args.device_profile, "--force"], input="no\n", text=True, check=True,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        # Device profiles reserve up to 10 GB of userdata, and the emulator refuses to start
        # without about 12 GB free. The tests need far less.
        avd_home = Path(os.environ.get("ANDROID_AVD_HOME") or Path.home() / ".android" / "avd")
        config = avd_home / f"{self.avd}.avd" / "config.ini"
        lines = [line for line in config.read_text().splitlines() if not line.startswith("disk.dataPartition.size")]
        config.write_text("\n".join(lines + [f"disk.dataPartition.size={self.args.data_partition}"]) + "\n")

    def start_emulator(self) -> None:
        log(f"booting {self.avd} as {self.device.serial}")
        with open(self.work / "emulator.log", "w") as log_file:
            self.emulator_process = subprocess.Popen(
                [self.sdk.emulator, "-avd", self.avd, "-port", str(self.device.port), "-no-window", "-no-audio",
                 "-no-boot-anim", "-no-snapshot", "-wipe-data", "-gpu", "swiftshader_indirect",
                 "-memory", "2048"], stdout=log_file, stderr=subprocess.STDOUT)
        wait_for("emulator to boot", self.emulator_booted, self.args.boot_timeout, 3)
        self.device.wait_boot(self.args.boot_timeout)
        log(f"booted Android {self.device.release()} (SDK {self.device.sdk_int()})")

    def emulator_booted(self) -> bool:
        if self.emulator_process.poll() is not None:
            tail = (self.work / "emulator.log").read_text(errors="replace").strip().splitlines()[-3:]
            raise Fatal(f"emulator exited with {self.emulator_process.returncode}: " + " | ".join(tail))
        return self.device.booted()

    def install_and_pair(self, apk: Path) -> str:
        d = self.device
        d.adb("install", "-r", str(apk), timeout=300)
        grants = PERMISSIONS + (["android.permission.POST_NOTIFICATIONS"] if d.sdk_int() >= 33 else [])
        for permission in grants:
            d.shell(f"pm grant {PACKAGE} {permission}")
        d.shell(f"dumpsys deviceidle whitelist +{PACKAGE}", check=False)
        link = self.gateway.pairing_link()
        d.shell(f"am start -W -a android.intent.action.VIEW -d '{link}' {PACKAGE}")
        d.tap_text("Pair phone", timeout=90)
        lnp = ""
        if d.sdk_int() >= 37:
            # Android 17 asks for local network access because the test gateway is at 10.0.2.2.
            d.tap_text("Allow", timeout=60, scroll=False)
            dump = d.shell(f"dumpsys package {PACKAGE}")
            if "android.permission.ACCESS_LOCAL_NETWORK: granted=true" not in dump:
                raise Failure("local network permission was not granted")
            lnp = "; local network permission requested and granted"
        wait_for("device online after pairing", self.gateway.online, 120)
        self.ids["device_id"] = self.gateway.device()["device_id"]
        sims = wait_for("SIM inventory", lambda: self.gateway.device()["sims"], 120)
        self.ids["sim_id"] = sims[0]["sim_id"]
        return f"{len(sims)} SIM(s), carrier {sims[0].get('carrier')!r}{lnp}"

    # ---- checks ------------------------------------------------------------------------------
    def check(self, name: str, fn) -> bool:
        started = time.monotonic()
        try:
            detail = fn() or ""
            ok = True
        except Exception as error:  # noqa: BLE001 - record and continue with the next check
            detail, ok = str(error)[:1000], False
        seconds = round(time.monotonic() - started, 1)
        self.results.append({"check": name, "ok": ok, "seconds": seconds, "detail": detail})
        log(f"{'PASS' if ok else 'FAIL'} {name} ({seconds:.0f}s) {detail}")
        return ok

    @staticmethod
    def nonce(label: str) -> str:
        return f"hbe2e{label}{uuid.uuid4().hex[:10]}"

    def send(self, text: str, *, queue: bool = False, key: str | None = None) -> dict:
        body = {"device_id": self.ids["device_id"], "sim_id": self.ids["sim_id"], "recipient": self.device.number,
                "text": text, "allow_queue": queue, "idempotency_key": key or uuid.uuid4().hex, "wait_ms": 5000}
        if queue:
            body["expires_at"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 900))
        return self.gateway.api("send_sms", body)

    def enable_sending(self) -> str:
        d = self.device
        d.shell(f"am start -W -n {PACKAGE}/.MainActivity", check=False)
        d.tap_text("Allow remote sending", timeout=120)
        d.tap_text("Allow sending", timeout=30, scroll=False)
        wait_for("sending_enabled at gateway", lambda: self.gateway.device()["sending_enabled"], 60)
        return "switch + cost confirmation dialog"

    def check_history(self, history_text: str) -> str:
        wait_for("pre-pairing SMS synced", lambda: self.gateway.find(history_text, "incoming"), 180)
        return "SMS received before pairing was uploaded"

    def check_inbound(self) -> str:
        text = self.nonce("in")
        self.device.inject_sms("5551230001", f"Inbound {text}")
        started = time.monotonic()
        message = wait_for("inbound SMS at gateway", lambda: self.gateway.find(text, "incoming"), 120, 1)[0]
        if "5551230001" not in message["address_original"]:
            raise Failure(f"unexpected address {message['address_original']}")
        return f"synced in {time.monotonic() - started:.1f}s"

    def check_send(self, length: int = 0) -> str:
        token = self.nonce("out")
        text = (token + " " + "multipart " * 60)[:length] if length else f"Outbound {token}"
        command = self.send(text)
        final = self.gateway.wait_status(command["command_id"], TERMINAL, 120)
        if final["state"] not in ("submitted", "delivered"):
            raise Failure(f"send ended {final['state']}: {final.get('reason')}")
        try:
            final = self.gateway.wait_status(command["command_id"], {"delivered"}, 45)
        except Failure:
            pass
        wait_for("sent SMS synced as outgoing", lambda: self.gateway.find(token, "outgoing"), 120)
        rows = self.device.shell("content query --uri content://sms/sent --projection body:status", check=False)
        if token not in rows:
            raise Failure("sent SMS missing from the phone's Sent folder")
        parts = len(final.get("parts") or [])
        if length and parts < 2:
            raise Failure(f"expected a multipart send, got {parts} part report(s)")
        return f"{final['state']}, parts={parts}, in phone Sent folder, synced back as outgoing"

    def check_idempotency(self) -> str:
        key = uuid.uuid4().hex
        token = self.nonce("idem")
        first = self.send(f"Idempotent {token}", key=key)
        second = self.send(f"Idempotent {token}", key=key)
        if first["command_id"] != second["command_id"]:
            raise Failure("same idempotency key produced two commands")
        self.gateway.wait_status(first["command_id"], {"submitted", "delivered"}, 120)
        wait_for("outgoing synced", lambda: self.gateway.find(token, "outgoing"), 120)
        time.sleep(10)
        count = len(self.gateway.find(token, "outgoing"))
        if count != 1:
            raise Failure(f"expected exactly one outgoing SMS, found {count}")
        return "one command, one SMS"

    def check_gateway_restart(self) -> str:
        self.gateway.restart()
        started = time.monotonic()
        wait_for("reconnect after gateway restart", self.gateway.online, 180)
        elapsed = time.monotonic() - started
        return f"reconnected in {elapsed:.0f}s; {self.check_inbound()}"

    def check_process_kill(self) -> str:
        d = self.device
        pid = d.app_pid()
        if not pid:
            raise Failure("app process not running")
        # run-as kills as the app's own UID, which works on Play Store images where adb cannot be root.
        # Older SELinux policy (Android 13) denies that signal, so fall back to root there.
        d.shell(f"run-as {PACKAGE} kill -9 {pid}", check=False)
        time.sleep(1)
        if d.app_pid() == pid:
            d.adb("root", check=False, timeout=60)
            time.sleep(3)
            d.adb("wait-for-device", timeout=60)
            d.shell(f"kill -9 {pid}")
        started = time.monotonic()
        wait_for("service restarted and reconnected",
                 lambda: d.app_pid() not in ("", pid) and self.gateway.online(), 300, 3)
        elapsed = time.monotonic() - started
        return f"sticky service restarted; online {elapsed:.0f}s after kill -9; {self.check_inbound()}"

    def check_network_loss(self) -> str:
        d = self.device
        d.shell("svc wifi disable; svc data disable", check=False)
        try:
            started = time.monotonic()
            wait_for("gateway marks phone offline", lambda: not self.gateway.online(), 300, 3)
            offline_after = time.monotonic() - started
            offline_text = self.nonce("offline")
            d.inject_sms("5551230002", f"Offline {offline_text}")
            queued = self.send(f"Queued {self.nonce('queued')}", queue=True)
            if queued["state"] != "queued":
                raise Failure(f"queued send state {queued['state']}")
            time.sleep(5)
        finally:
            d.shell("svc wifi enable; svc data enable", check=False)
        started = time.monotonic()
        wait_for("reconnect after network restored", self.gateway.online, 300, 3)
        elapsed = time.monotonic() - started
        wait_for("SMS received while offline synced", lambda: self.gateway.find(offline_text, "incoming"), 180)
        final = self.gateway.wait_status(queued["command_id"], TERMINAL, 180)
        if final["state"] not in ("submitted", "delivered"):
            raise Failure(f"queued send ended {final['state']}: {final.get('reason')}")
        return (f"offline detected after {offline_after:.0f}s; reconnected {elapsed:.0f}s after network returned; "
                f"offline SMS synced; queued send {final['state']}")

    def check_reboot(self) -> str:
        d = self.device
        d.adb("reboot", timeout=60)
        time.sleep(15)
        d.wait_boot(self.args.boot_timeout)
        # The gateway may still show the pre-reboot session, so prove recovery with a fresh inbound SMS.
        wait_for("reconnect after reboot without opening the app", self.gateway.online, 300, 3)
        return f"bridge running after boot without opening the app; inbound {self.check_inbound()}"

    def check_instrumented(self) -> str:
        src = self.work / "android-app"
        if not src.is_dir():
            raise Failure("instrumented tests need the scratch Android build (omit --apk)")
        env = dict(self.env, ANDROID_SERIAL=self.device.serial)
        run(["./gradlew", "-q", "--console=plain", ":app:connectedDebugAndroidTest"], cwd=src, env=env, timeout=1800)
        return "connectedDebugAndroidTest passed"

    # ---- orchestration -----------------------------------------------------------------------
    def execute(self) -> int:
        log(f"work directory {self.work}")
        info: dict = {}
        try:
            self.make_tls()
            apk = self.build_apk()
            self.gateway.initialize()
            self.gateway.start()
            self.create_avd()
            self.start_emulator()
            info = {"release": self.device.release(), "sdk_int": self.device.sdk_int()}
            history = self.nonce("history")
            self.device.inject_sms("5551230003", f"History {history}")
            time.sleep(3)
            if self.check("install, grant and pair via deep link", lambda: self.install_and_pair(apk)):
                self.check("history sync", lambda: self.check_history(history))
                self.check("inbound SMS", self.check_inbound)
                if self.check("enable remote sending in app", self.enable_sending):
                    self.check("send SMS (single part)", self.check_send)
                    self.check("send SMS (multipart, 400 chars)", lambda: self.check_send(400))
                    self.check("idempotent retry sends once", self.check_idempotency)
                self.check("gateway restart recovery", self.check_gateway_restart)
                self.check("app process kill -9 recovery", self.check_process_kill)
                self.check("network loss: offline inbound + queued send", self.check_network_loss)
                self.check("reboot recovery (BootReceiver)", self.check_reboot)
            if self.args.instrumented:
                self.check("instrumented tests", self.check_instrumented)
        except Exception as error:  # noqa: BLE001
            self.results.append({"check": "harness", "ok": False, "seconds": 0, "detail": str(error)[:1500]})
            log(f"HARNESS ERROR: {error}")
        finally:
            (self.work / "gateway.log").write_text(self.gateway.logs())
            (self.work / "logcat.txt").write_text(self.device.shell("logcat -d -v time", check=False, timeout=60)
                                                  if self.emulator_process else "")
            self.cleanup()
        summary = {"image": self.args.image, **info, "avd": self.avd,
                   "passed": sum(r["ok"] for r in self.results), "failed": sum(not r["ok"] for r in self.results),
                   "results": self.results, "finished_at": time.strftime("%Y-%m-%dT%H:%M:%S%z")}
        report = Path(self.args.report) if self.args.report else self.work / "report.json"
        report.write_text(json.dumps(summary, indent=2) + "\n")
        log(f"report {report}: passed={summary['passed']} failed={summary['failed']}")
        return 0 if summary["failed"] == 0 and summary["passed"] > 0 else 1

    def cleanup(self) -> None:
        if self.args.keep:
            log("--keep: leaving the emulator, AVD and gateway running")
            return
        if self.emulator_process:
            run([self.sdk.adb, "-s", self.device.serial, "emu", "kill"], check=False, timeout=30)
            try:
                self.emulator_process.wait(60)
            except subprocess.TimeoutExpired:
                self.emulator_process.kill()
        self.gateway.stop()
        subprocess.run([self.sdk.avdmanager, "delete", "avd", "-n", self.avd],
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        for name in ("android-app", "ca", "secrets", "data", "tls", "app-ca.crt"):
            path = self.work / name
            shutil.rmtree(path, ignore_errors=True) if path.is_dir() else path.unlink(missing_ok=True)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--image", required=True,
                        help="installed system image, e.g. 'system-images;android-34;default;arm64-v8a'")
    parser.add_argument("--sdk", default=os.environ.get("ANDROID_HOME") or os.environ.get("ANDROID_SDK_ROOT")
                        or str(Path.home() / "Library" / "Android" / "sdk"))
    parser.add_argument("--java-home", default=os.environ.get("JAVA_HOME"))
    parser.add_argument("--gateway-image", default="handsetbridge-gateway:local")
    parser.add_argument("--gateway-port", type=int, default=28443)
    parser.add_argument("--emulator-port", type=int, default=5580)
    parser.add_argument("--device-profile", default="pixel_6")
    parser.add_argument("--avd", help="name of the AVD to create (default hb-e2e-api<level>); deleted afterwards")
    parser.add_argument("--apk", help="prebuilt debug APK that already trusts the CA in --work/ca")
    parser.add_argument("--work", help="scratch directory (default: a new temporary directory)")
    parser.add_argument("--report", help="where to write the JSON report (default: <work>/report.json)")
    parser.add_argument("--boot-timeout", type=float, default=900)
    parser.add_argument("--data-partition", default="4G", help="AVD userdata size (default 4G)")
    parser.add_argument("--instrumented", action="store_true", help="also run connectedDebugAndroidTest")
    parser.add_argument("--keep", action="store_true", help="leave the emulator, AVD and gateway for debugging")
    args = parser.parse_args()
    for tool in ("docker", "openssl", "git"):
        if not shutil.which(tool):
            print(f"{tool} is required", file=sys.stderr)
            return 2
    return Harness(args).execute()


if __name__ == "__main__":
    sys.exit(main())
