#!/usr/bin/env python3
"""Helpers for teams-e2e.sh that need HTTP sessions or a protocol.

  token <base> <user> <password>             sign in, create an access token, print it
  sso   <base> <provider> <user> <password>  sign in through Dex's login form, print /auth/me as JSON
  mcp   <cloudify-cli> [args...]             talk MCP to `cloudify mcp`, print a JSON summary
"""
import html
import http.cookiejar
import json
import re
import subprocess
import sys
import urllib.parse
import urllib.request


def session():
    jar = http.cookiejar.CookieJar()
    return urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))


def call(op, method, url, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method,
                                 headers={"Content-Type": "application/json", "X-Cloudify": "1"})
    with op.open(req, timeout=30) as r:
        return json.loads(r.read() or b"{}")


def token(base, user, password):
    op = session()
    call(op, "POST", base + "/api/v1/auth/login", {"username": user, "password": password})
    res = call(op, "POST", base + "/api/v1/tokens", {"name": "e2e"})
    print(res.get("token") or res["secret"])


def sso(base, provider, user, password):
    op = session()
    # Cloudify → Dex (its only connector shows the login form).
    with op.open(f"{base}/api/v1/auth/sso/{provider}/start?next=/", timeout=30) as r:
        page, url = r.read().decode(), r.geturl()
    m = re.search(r'<form[^>]*action="([^"]+)"', page)
    if not m:
        sys.exit("no login form at " + url + ":\n" + page[:500])
    action = urllib.parse.urljoin(url, html.unescape(m.group(1)))
    form = urllib.parse.urlencode({"login": user, "password": password}).encode()
    # Dex → Cloudify's callback → the "Signing you in" page.
    with op.open(urllib.request.Request(action, data=form, method="POST"), timeout=30) as r:
        done = r.read().decode()
    if "Signing you in" not in done:
        sys.exit("sign-in did not finish:\n" + done[:800])
    print(json.dumps(call(op, "GET", base + "/api/v1/auth/me")))


def mcp(cli, *args):
    p = subprocess.Popen([cli, "mcp", *args], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
    n = 0

    def rpc(method, params=None, notify=False):
        nonlocal n
        msg = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            msg["params"] = params
        if not notify:
            n += 1
            msg["id"] = n
        p.stdin.write(json.dumps(msg) + "\n")
        p.stdin.flush()
        if notify:
            return None
        while True:
            line = p.stdout.readline()
            if not line:
                sys.exit("mcp server closed")
            out = json.loads(line)
            if out.get("id") == n:
                if "error" in out:
                    sys.exit("mcp error: " + json.dumps(out["error"]))
                return out["result"]

    init = rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "e2e", "version": "1"}})
    rpc("notifications/initialized", notify=True)
    tools = rpc("tools/list")["tools"]
    pods = rpc("tools/call", {"name": "pods_ls", "arguments": {}})
    denied = rpc("tools/call", {"name": "nodes_ls", "arguments": {}}) if any(t["name"] == "nodes_ls" for t in tools) else None
    p.stdin.close()
    p.wait(timeout=10)
    print(json.dumps({
        "server": init["serverInfo"]["name"],
        "tools": len(tools),
        "has_pods_rm": any(t["name"] == "pods_rm" for t in tools),
        "pods_ls": pods["content"][0]["text"],
        "pods_ls_error": pods.get("isError", False),
        "nodes_ls_error": denied.get("isError", False) if denied else None,
    }))


if __name__ == "__main__":
    {"token": token, "sso": sso, "mcp": mcp}[sys.argv[1]](*sys.argv[2:])
