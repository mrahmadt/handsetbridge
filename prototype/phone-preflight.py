"""Read-only intake for ONE already-authorized physical USB Android device."""

import datetime
import json
import subprocess
import sys


def adb(*args):
    return subprocess.run(["adb", *args], text=True, capture_output=True, timeout=15)


def main():
    utc = datetime.datetime.now(datetime.timezone.utc).isoformat()
    state = adb("-d", "get-state")
    if state.returncode or state.stdout.strip() != "device":
        error = (state.stderr + state.stdout).lower()
        if "unauthorized" in error:
            status = "usb_authorization_required"
        elif "more than one" in error:
            status = "multiple_usb_devices"
        elif "no devices" in error or "device not found" in error:
            status = "no_usb_device"
        else:
            status = "usb_unavailable"
        print(json.dumps({"utc": utc, "status": status}))
        return 2
    result = adb("-d", "get-serialno")
    if result.returncode or not result.stdout.strip():
        raise RuntimeError("The USB device disappeared before intake")
    serial = result.stdout.strip()  # Target pin only; never included in the report.

    def shell(*args):
        result = adb("-s", serial, "shell", *args)
        if result.returncode:
            raise RuntimeError("Device did not complete the read-only intake")
        return result.stdout.strip()

    if shell("getprop", "ro.kernel.qemu") == "1" or serial.startswith("emulator-"):
        raise RuntimeError("Emulators cannot produce physical-device evidence")
    props = {key: shell("getprop", prop) for key, prop in [
        ("manufacturer", "ro.product.manufacturer"), ("model", "ro.product.model"),
        ("android", "ro.build.version.release"), ("api", "ro.build.version.sdk"),
        ("security_patch", "ro.build.version.security_patch"), ("sim_state", "gsm.sim.state"),
    ]}
    props["default_sms_app"] = shell("cmd", "role", "get-role-holders", "android.app.role.SMS") or None
    package = "org.example.yana.probe"
    props["probe_installed"] = "package:" + package in shell("pm", "list", "packages", package).splitlines()
    print(json.dumps({"utc": utc, "status": "physical_usb_intake_only", **props}, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
