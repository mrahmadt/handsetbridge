"""End-to-end capture/replay check. Only for a fresh, disposable Android AVD."""

import argparse
from collections import Counter
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import xml.etree.ElementTree as ET


ROOT = Path(__file__).resolve().parents[1]
PACKAGE = "org.example.yana.probe"
FIXTURE_SENDER = "2025550147"
BACKFILL = "YanaLabBeforeInstall"
ONLINE = "YanaLabOnline"
OFFLINE = "YanaLabOffline"
MULTIPART = "YanaLabMultipart" + "0123456789" * 22
UNICODE = "YanaLabUnicode مرحبا"
CORPUS = [BACKFILL, ONLINE, OFFLINE, MULTIPART, UNICODE]


def command(*args, cwd=None, input_text=None, timeout=60, env=None):
    p = subprocess.run(args, cwd=cwd, input=input_text, text=True,
                       capture_output=True, timeout=timeout, env=env)
    if p.returncode:
        raise RuntimeError(f"{Path(args[0]).name} failed: {p.stderr[-1200:]}")
    return p.stdout.strip()


def wait_for(description, check, timeout=45):
    deadline = time.monotonic() + timeout
    while True:
        result = check()
        if result:
            return result
        if time.monotonic() >= deadline:
            raise RuntimeError(f"Timed out: {description}")
        time.sleep(0.5)


class Device:
    def __init__(self, serial, expected_name):
        if not re.fullmatch(r"emulator-[0-9]+", serial):
            raise ValueError("A physical device is never a valid lab target")
        self.serial = serial
        name = self.adb("emu", "avd", "name").splitlines()[0]
        if self.adb("shell", "getprop", "ro.kernel.qemu") != "1" or name != expected_name:
            raise ValueError("Refusing to touch any device other than this run's new emulator")
        if self.adb("shell", "pm", "list", "packages", PACKAGE):
            raise ValueError("Probe already installed: use a fresh AVD; existing data is not a test fixture")
        size = self.adb("shell", "wm", "size")
        self.width, self.height = map(int, re.findall(r"(\d+)x(\d+)", size)[-1])

    def adb(self, *args, **kw):
        return command("adb", "-s", self.serial, *args, **kw)

    def role(self):
        return self.adb("shell", "cmd", "role", "get-role-holders", "android.app.role.SMS")

    def launch(self):
        self.adb("shell", "am", "start", "-W", "-n", f"{PACKAGE}/.MainActivity")

    def nodes(self):
        path = "/data/local/tmp/yana-lab-ui.xml"
        self.adb("shell", "uiautomator", "dump", path)
        return list(ET.fromstring(self.adb("exec-out", "cat", path)).iter("node"))

    def tap(self, node):
        x1, y1, x2, y2 = map(int, re.findall(r"\d+", node.get("bounds")))
        if x1 >= x2 or y1 >= y2:
            raise RuntimeError("UI control is not visible")
        self.adb("shell", "input", "tap", str((x1+x2)//2), str((y1+y2)//2))

    def find(self, label, field=False):
        visible = []
        for _ in range(8):
            nodes = self.nodes()
            visible = [n.get("text", "") for n in nodes if n.get("text")]
            for i, n in enumerate(nodes):
                if n.get("package") != PACKAGE or n.get("text", "").casefold() != label.casefold():
                    continue
                if not field:
                    return n
                if i+1 < len(nodes) and nodes[i+1].get("class") == "android.widget.EditText":
                    return nodes[i+1]
            self.swipe(up=True)
        raise RuntimeError(f"Probe control unavailable: {label}; visible text: {visible}")

    def swipe(self, up):
        y1, y2 = (0.83, 0.38) if up else (0.38, 0.83)
        x = str(self.width // 2)
        self.adb("shell", "input", "swipe", x, str(int(self.height*y1)),
                 x, str(int(self.height*y2)), "420")

    def allow_prompts(self):
        # Only the OS's ordinary Allow button. No ADB grants, AppOps or role changes.
        for _ in range(5):
            nodes = self.nodes()
            allow = next((n for n in nodes
                          if n.get("package", "").endswith(".permissioncontroller")
                          and n.get("resource-id", "").endswith(":id/permission_allow_button")), None)
            if allow is None:
                return
            self.tap(allow)
        raise RuntimeError("Unexpected permission prompt sequence")

    def deny_prompts(self):
        # Exercise the OS's ordinary denial path; never change AppOps directly.
        for _ in range(5):
            nodes = self.nodes()
            controller = [n for n in nodes
                          if n.get("package", "").endswith(".permissioncontroller")]
            if not controller:
                return
            deny = next((n for n in nodes
                         if n.get("package", "").endswith(".permissioncontroller")
                         and n.get("resource-id", "").endswith(":id/permission_deny_button")), None)
            if deny is None:
                raise RuntimeError("Permission prompt has no recognized deny button")
            self.tap(deny)
        raise RuntimeError("Unexpected permission prompt sequence")

    def allow_capture_prompts_with_notification_denied(self):
        for _ in range(5):
            nodes = self.nodes()
            controller = [n for n in nodes
                          if n.get("package", "").endswith(".permissioncontroller")]
            if not controller:
                return
            notification_prompt = any("notification" in n.get("text", "").casefold()
                                      for n in controller)
            suffix = ":id/permission_deny_button" if notification_prompt else ":id/permission_allow_button"
            button = next((n for n in controller
                           if n.get("resource-id", "").endswith(suffix)), None)
            if button is None:
                raise RuntimeError("Permission prompt has no recognized allow/deny button")
            self.tap(button)
        raise RuntimeError("Unexpected permission prompt sequence")

    def has_grant(self, permission):
        info = self.adb("shell", "dumpsys", "package", PACKAGE)
        return f"android.permission.{permission}: granted=true" in info

    def fill(self, label, value):
        if not re.fullmatch(r"[a-zA-Z0-9:/.-]+", value):
            raise ValueError("Only generated lab input is permitted")
        self.tap(self.find(label, field=True))
        # Pass disposable input through stdin, not host process arguments or logs.
        self.adb("shell", input_text=f"input text '{value}'\ninput keyevent 111\n")

    def sms_fixture(self, text):
        result = self.adb("emu", "sms", "send", FIXTURE_SENDER, text)
        if not result.endswith("OK"):
            raise RuntimeError("Virtual modem rejected the synthetic fixture")

    def transport(self):
        state = self.adb("shell", "dumpsys", "connectivity")
        active = re.search(r"Active default network: (\d+)", state)
        if not active:
            return None
        pattern = r"NetworkAgentInfo\{network\{" + active[1] + r"\}.*?Transports: (\w+)"
        network = re.search(pattern, state)
        return network[1] if network else None


@contextmanager
def fresh_emulator(work, port):
    sdk = Path(os.environ["ANDROID_HOME"])
    name = "yana-synthetic-" + secrets.token_hex(5)
    home = work / "avds"
    home.mkdir()
    env = dict(os.environ, ANDROID_AVD_HOME=str(home))
    with socket.socket() as console, socket.socket() as bridge:
        console.bind(("127.0.0.1", port))
        bridge.bind(("127.0.0.1", port+1))
    command("avdmanager", "create", "avd", "--name", name,
            "--package", "system-images;android-37.0;google_apis_playstore;arm64-v8a",
            "--device", "pixel", env=env, input_text="no\n")
    with (work / "emulator.log").open("w") as log:
        proc = subprocess.Popen([str(sdk / "emulator/emulator"), "-avd", name, "-port", str(port),
                                 "-no-window", "-no-audio", "-no-snapshot", "-gpu", "swiftshader_indirect",
                                 "-cores", "2", "-memory", "2048"],
                                env=env, stdout=log, stderr=log)
        serial = f"emulator-{port}"
        try:
            def registered():
                if proc.poll() is not None:
                    tail = (work / "emulator.log").read_text(errors="replace").splitlines()[-12:]
                    raise RuntimeError(f"Emulator exited ({proc.returncode}):\n" + "\n".join(tail))
                return any(line.split() == [serial, "device"] for line in command("adb", "devices").splitlines())
            wait_for("ADB registration for this emulator", registered, 150)
            wait_for("fresh emulator boot", lambda: command("adb", "-s", serial, "shell", "getprop",
                                                            "sys.boot_completed") == "1", 150)
            dev = Device(serial, name)
            if dev.adb("shell", "getprop", "ro.build.version.sdk") != "37":
                raise RuntimeError("Unexpected Android build")
            yield dev
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=30)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()


def build_lab(work):
    # Do not change the project's source sets or trust store. The lab APK trusts
    # only this run's CA for the emulator's host alias, with normal SAN checking.
    android = work / "android"
    for path in ["build.gradle.kts", "settings.gradle.kts", "gradle.properties", "gradlew",
                 "gradle/wrapper", "app/build.gradle.kts", "app/src/main", "app/src/androidTest"]:
        origin, dest = ROOT / "android" / path, android / path
        dest.parent.mkdir(parents=True, exist_ok=True)
        if origin.is_dir():
            shutil.copytree(origin, dest)
        else:
            shutil.copy2(origin, dest)
    debug = android / "app/src/debug"
    raw = debug / "res/raw"
    xml = debug / "res/xml"
    raw.mkdir(parents=True)
    xml.mkdir()
    ca = raw / "lab_ca.pem"
    command("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=Disposable emulator lab CA", "-addext", "basicConstraints=critical,CA:TRUE",
            "-keyout", "ca.key", "-out", str(ca), cwd=work)
    command("openssl", "req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=10.0.2.2",
            "-addext", "subjectAltName=IP:10.0.2.2", "-addext", "extendedKeyUsage=serverAuth",
            "-keyout", "server.key", "-out", "server.csr", cwd=work)
    command("openssl", "x509", "-req", "-in", "server.csr", "-CA", str(ca),
            "-CAkey", "ca.key", "-set_serial", "1", "-copy_extensions", "copy", "-days", "1",
            "-out", "server.pem", cwd=work)
    (debug / "AndroidManifest.xml").write_text(
        '<manifest xmlns:android="http://schemas.android.com/apk/res/android">'
        '<application android:networkSecurityConfig="@xml/lab_network" /></manifest>')
    (xml / "lab_network.xml").write_text(
        '<network-security-config><domain-config cleartextTrafficPermitted="false">'
        '<domain>10.0.2.2</domain><trust-anchors><certificates src="@raw/lab_ca"/>'
        '</trust-anchors></domain-config></network-security-config>')
    suite = android / "app/src/androidTest"
    shutil.copyfile(ROOT / "emulator-lab/VirtualInboxTest.kt",
                    suite / "java/org/example/yana/probe/VirtualInboxTest.kt")
    (suite / "assets").mkdir(exist_ok=True)
    (suite / "assets/lab-corpus.json").write_text(json.dumps(CORPUS))
    command("./gradlew", "--quiet", "--no-daemon", ":app:assembleDebug", ":app:assembleDebugAndroidTest",
            cwd=android, timeout=360)
    command("go", "build", "-o", str(work / "sink"), ".", cwd=ROOT / "gateway", timeout=180)
    apks = android / "app/build/outputs/apk"
    return apks / "debug/app-debug.apk", apks / "androidTest/debug/app-debug-androidTest.apk"


@contextmanager
def sink(work, port):
    with (work / "sink.log").open("a") as log:
        server = subprocess.Popen([str(work / "sink"), "-listen", f"127.0.0.1:{port}",
                                   "-cert", "server.pem", "-key", "server.key", "-token-file", "token",
                                   "-receipts", "receipts.jsonl"], cwd=work, stdout=log, stderr=log)
        try:
            def ready():
                if server.poll() is not None:
                    raise RuntimeError("Lab sink exited before accepting a connection")
                try:
                    with socket.create_connection(("127.0.0.1", port), timeout=1):
                        return True
                except ConnectionRefusedError:
                    return False
            wait_for("loopback sink startup", ready, 10)
            yield
        finally:
            server.terminate()
            server.wait(timeout=10)


def frames(work):
    path = work / "receipts.jsonl"
    # A writer may have started appending the last line when we read.
    data = path.read_bytes() if path.exists() else b""
    return [json.loads(line) for line in data.split(b"\n")[:-1]]


def exercise(dev, work):
    role = dev.role()
    if not role or role == PACKAGE:
        raise RuntimeError("A separate default SMS app must already be present")
    print("Default SMS before install:", role, flush=True)
    apk, test_apk = build_lab(work)
    dev.sms_fixture(BACKFILL)
    secret = secrets.token_hex(32)
    (work / "token").write_text(secret)
    (work / "token").chmod(0o600)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    dev.adb("install", str(apk))
    try:
        dev.adb("install", str(test_apk))
        dev.launch()
        dev.tap(dev.find("Request capture permissions"))
        dev.allow_capture_prompts_with_notification_denied()
        grants = ["READ_SMS", "RECEIVE_SMS", "READ_PHONE_STATE"]
        missing = [g for g in grants if not dev.has_grant(g)]
        if missing:
            raise RuntimeError("Normal runtime prompts did not grant: " + ", ".join(missing))
        if dev.has_grant("POST_NOTIFICATIONS"):
            raise RuntimeError("Notification permission was not denied")
        dev.tap(dev.find("Start visible connection and capture"))
        prompt = "Capture and notification permissions are required for this visible probe."
        if not any(n.get("text") == prompt for n in dev.nodes()):
            raise RuntimeError("Missing or unclear notification-denial explanation")
        if dev.has_grant("POST_NOTIFICATIONS"):
            raise RuntimeError("Probe requested notification permission without operator action")
        print("Denied notifications keep capture stopped and show a clear explanation.", flush=True)
        dev.tap(dev.find("OK"))
        for _ in range(8):
            dev.swipe(up=False)
        dev.tap(dev.find("Request capture permissions"))
        dev.allow_prompts()
        if not dev.has_grant("POST_NOTIFICATIONS"):
            raise RuntimeError("Normal notification permission prompt did not grant")
        dev.tap(dev.find("Allow LAN access (Android 17+)"))
        dev.deny_prompts()
        if dev.has_grant("ACCESS_LOCAL_NETWORK"):
            raise RuntimeError("Local-network permission was not denied")
        if dev.has_grant("SEND_SMS"):
            raise RuntimeError("Unexpected SEND_SMS grant before any send request")
        print("Capture permissions granted; local-network permission denied; SEND_SMS not granted.", flush=True)
        # The LAN control appears below the credential fields. Return to the top.
        for _ in range(4):
            dev.swipe(up=False)
        dev.tap(dev.find("Read history / reconcile now"))
        dev.fill("WSS URL, ending /probe", f"wss://10.0.2.2:{port}/probe")
        dev.fill("Disposable sink token (32+ characters)", secret)
        with sink(work, port):
            dev.tap(dev.find("Start visible connection and capture"))
            time.sleep(6)
            if frames(work):
                raise RuntimeError("Local sink received telemetry without LAN permission")
            print("Denied local-network permission blocked the local WSS route.", flush=True)
            dev.tap(dev.find("Stop connection and capture"))
            time.sleep(1)
            dev.tap(dev.find("Allow LAN access (Android 17+)"))
            dev.allow_prompts()
            if not dev.has_grant("ACCESS_LOCAL_NETWORK"):
                raise RuntimeError("Normal LAN permission unavailable")
            print("LAN permission granted through the OS prompt.", flush=True)
            dev.tap(dev.find("Start visible connection and capture"))
            wait_for("first authenticated WSS receipt", lambda: frames(work), 75)
            if dev.role() != role:
                raise RuntimeError("Default role changed during capture")
            dev.sms_fixture(ONLINE)
            def received(n):
                counts = Counter(f["kind"] for f in frames(work))
                return counts["provider"] >= n+1 and counts["incoming"] >= n
            wait_for("online virtual-modem broadcast AND provider receipt", lambda: received(1))
            print("Online fixture: broadcast and provider receipts committed.", flush=True)
        time.sleep(2)
        dev.sms_fixture(OFFLINE)
        time.sleep(3)
        started = time.monotonic()
        with sink(work, port):
            wait_for("offline fixture replay after sink restart", lambda: received(2), 90)
            seconds = time.monotonic() - started
            print(f"Sink restart to catch-up: {seconds:.1f}s (one observation).", flush=True)
            wait_for("initial emulator Wi-Fi transport", lambda: dev.transport() == "WIFI")
            dev.adb("shell", "svc", "wifi", "disable")
            wait_for("emulated mobile transport", lambda: dev.transport() == "CELLULAR")
            dev.sms_fixture(MULTIPART)
            wait_for("multipart receipt after cell handoff", lambda: received(3))
            dev.adb("shell", "svc", "wifi", "enable")
            wait_for("return to emulator Wi-Fi", lambda: dev.transport() == "WIFI")
            dev.sms_fixture(UNICODE)
            wait_for("Unicode receipt after Wi-Fi handoff", lambda: received(4))
            events = frames(work)
            counts = Counter(f["kind"] for f in events)
            if counts["provider"] != len(CORPUS) or counts["incoming"] != 4 or counts["send"] != 0:
                raise RuntimeError(f"Unexpected synthetic fixture counts: {dict(counts)}")
            parts = [f["parts"] for f in events if f["kind"] == "incoming"]
            if max(parts) < 2:
                raise RuntimeError("No multipart broadcast observed")
            if len({f["stream_id"] for f in events}) != 1 or [f["seq"] for f in events] != list(range(1, len(events)+1)):
                raise RuntimeError("Lost, duplicated or noncontiguous journal sequence")
            if len({f["fingerprint"] for f in events if f["kind"] == "provider"}) != len(CORPUS):
                raise RuntimeError("Distinct fixtures did not produce distinct provider fingerprints")
            if any(s in (work / "receipts.jsonl").read_text() for s in
                   ["YanaLab", FIXTURE_SENDER, secret, '"body":', '"address":']):
                raise RuntimeError("Sensitive fixture content escaped into the lab journal")
            print(f"WIFI -> CELLULAR -> WIFI. Counts: {dict(counts)}. Broadcast part counts: {parts}.", flush=True)
            dev.adb("shell", "am", "force-stop", PACKAGE)
            end = len(frames(work))
            # Give an incorrectly surviving connection more than a heartbeat interval.
            time.sleep(33)
            processes = dev.adb("shell", "ps", "-A", "-o", "NAME").splitlines()
            if len(frames(work)) != end or PACKAGE in (line.strip() for line in processes):
                raise RuntimeError("Process or telemetry continued after force-stop")
            print("No process or new receipt during 33s after explicit force-stop.", flush=True)
        result = dev.adb("shell", "am", "instrument", "-w", "-r", "-e", "class",
                         "org.example.yana.probe.VirtualInboxTest", PACKAGE + ".test/androidx.test.runner.AndroidJUnitRunner")
        if "OK (1 test)" not in result:
            raise RuntimeError("Provider content / durable fingerprint comparison failed: " + result[-1500:])
        print("Exact provider text, direction and local fingerprints matched for all synthetic fixtures.", flush=True)
    finally:
        dev.adb("shell", "rm", "-f", "/data/local/tmp/yana-lab-ui.xml")
        try:
            if dev.adb("shell", "pm", "list", "packages", PACKAGE + ".test"):
                dev.adb("uninstall", PACKAGE + ".test")
        finally:
            dev.adb("uninstall", PACKAGE)
    if dev.role() != role:
        raise RuntimeError("Default role changed after uninstall")
    print("Default SMS after uninstall:", role, flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=5580, help="Unused even emulator console port")
    port = parser.parse_args().port
    if not (5554 <= port <= 5682 and port % 2 == 0):
        raise SystemExit("Use an unused even emulator console port between 5554 and 5682")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="yana-capture-lab-") as directory:
        work = Path(directory)
        with fresh_emulator(work, port) as target:
            exercise(target, work)
