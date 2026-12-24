#!/usr/bin/env python3
"""Minimal MCP client for exercising a HandsetBridge gateway from the shell.

Usage:
  HB_API_KEY=... python3 scripts/mcp_call.py --origin https://localhost:8443 \
      [--ca path/to/ca.pem] tools/list
  HB_API_KEY=... python3 scripts/mcp_call.py --origin https://localhost:8443 \
      tool handsetbridge_list_devices '{}'

The API key is read from the environment so it never lands in shell history.
"""
import argparse
import json
import os
import ssl
import sys
import urllib.error
import urllib.request

PROTOCOL = "2026-07-28"


def post(origin, key, ctx, payload):
    method = payload["method"]
    extra = {"Mcp-Method": method}
    if method == "tools/call":
        extra["Mcp-Name"] = payload["params"]["name"]
    request = urllib.request.Request(
        origin.rstrip("/") + "/mcp",
        data=json.dumps(payload).encode(),
        method="POST",
        headers={
            "Authorization": "Bearer " + key,
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
            "MCP-Protocol-Version": PROTOCOL,
            **extra,
        },
    )
    try:
        with urllib.request.urlopen(request, context=ctx, timeout=60) as response:
            body = response.read().decode()
            content_type = response.headers.get("Content-Type", "")
    except urllib.error.HTTPError as error:
        return {"http_error": error.code, "body": error.read().decode()[:500]}
    if "text/event-stream" in content_type:
        for line in body.splitlines():
            if line.startswith("data:"):
                return json.loads(line[5:].strip())
        return {"error": "empty event stream"}
    return json.loads(body) if body.strip() else {}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--origin", required=True)
    parser.add_argument("--ca")
    parser.add_argument("action", choices=["tools/list", "tool"])
    parser.add_argument("name", nargs="?")
    parser.add_argument("arguments", nargs="?", default="{}")
    args = parser.parse_args()
    key = os.environ.get("HB_API_KEY")
    if not key:
        sys.exit("set HB_API_KEY")
    ctx = ssl.create_default_context(cafile=args.ca) if args.ca else ssl.create_default_context()
    meta = {
        "io.modelcontextprotocol/protocolVersion": PROTOCOL,
        "io.modelcontextprotocol/clientCapabilities": {},
    }
    if args.action == "tools/list":
        payload = {"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {"_meta": meta}}
    else:
        payload = {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": {
                "_meta": meta,
                "name": args.name,
                "arguments": json.loads(args.arguments),
            },
        }
    print(json.dumps(post(args.origin, key, ctx, payload), indent=2))


if __name__ == "__main__":
    main()
