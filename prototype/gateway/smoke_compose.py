"""Verify the LOCAL lab image via Docker Compose. Does not pull or publish images."""

import argparse
import json
import os
from pathlib import Path
import secrets
import ssl
import subprocess
import tempfile
import time
from http.client import RemoteDisconnected
from urllib.error import HTTPError, URLError
from urllib.request import build_opener, HTTPSHandler, ProxyHandler


def smoke(mask_emulated_avx2):
    os.umask(0o077)
    if os.getuid() == 0:
        raise RuntimeError("Run as a non-root lab user")
    endpoint = subprocess.check_output(
        ["docker", "context", "inspect", "--format", '{{(index .Endpoints "docker").Host}}'],
        text=True).strip()
    if not os.environ.get("DOCKER_HOST", endpoint).startswith("unix://"):
        raise RuntimeError("Use a local Docker Engine, not a remote context")
    with tempfile.TemporaryDirectory(prefix="yana-oci-") as directory:
        tls = Path(directory) / "tls"
        data = Path(directory) / "data"
        tls.mkdir()
        data.mkdir()
        (tls / "probe-token").write_text(secrets.token_hex(32))
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                        "-out", str(tls / "fullchain.pem"), "-keyout", str(tls / "tls.key")],
                       check=True, capture_output=True)
        context = ssl.create_default_context(cafile=str(tls / "fullchain.pem"))
        client = build_opener(ProxyHandler({}), HTTPSHandler(context=context))
        for arch in ["arm64", "amd64"]:
            env = dict(os.environ, LAB_UID=str(os.getuid()), LAB_GID=str(os.getgid()),
                       LAB_TLS_DIR=str(tls), LAB_DATA_DIR=str(data), DOCKER_DEFAULT_PLATFORM="linux/" + arch)
            args = ["docker", "compose", "-f", str(Path(__file__).with_name("compose.lab.yaml")),
                    "-p", "yana-lab-" + secrets.token_hex(5)]
            if mask_emulated_avx2 and arch == "amd64":
                overlay = Path(directory) / "emulation.yaml"
                overlay.write_text('services:\n  sink:\n    environment:\n      GODEBUG: "cpu.avx2=off"\n')
                args.extend(["-f", str(overlay)])
                print("Emulated amd64 diagnostic: AVX2 disabled only for this test container.", flush=True)
            try:
                subprocess.run(args + ["up", "--pull", "never", "-d"], env=env, check=True)
                port = subprocess.check_output(args + ["port", "sink", "8443"], env=env, text=True).strip()
                if port != "127.0.0.1:8443":
                    raise RuntimeError("Unexpected bind: " + port)
                for attempt in range(30):
                    try:
                        with client.open("https://localhost:8443/healthz", timeout=2) as res:
                            if json.load(res) != {"status": "probe-only"}:
                                raise RuntimeError("Unexpected TLS health response")
                        break
                    except (URLError, RemoteDisconnected):
                        if attempt == 29:
                            raise
                        time.sleep(0.5)
                try:
                    client.open("https://localhost:8443/probe", timeout=2)
                except HTTPError as err:
                    if err.code != 401:
                        raise
                else:
                    raise RuntimeError("Unauthenticated probe access succeeded")
                info = (data / "probe-receipts.jsonl").stat()
                if info.st_mode & 0o077 or info.st_size:
                    raise RuntimeError("Expected an empty, private journal")
                print(f"linux/{arch}: loopback TLS health, authentication and private journal passed", flush=True)
            finally:
                subprocess.run(args + ["down"], env=env, check=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mask-emulated-avx2", action="store_true",
                        help="Diagnostic for the documented Apple-host amd64 emulation failure")
    smoke(parser.parse_args().mask_emulated_avx2)
