#!/usr/bin/env python3
"""A stand-in Pterodactyl panel for migrate-e2e.sh: one server whose files
(owned by uid 988, like Wings) come as a .tar.gz.  Usage: fake_panel.py <ip> <port>"""
import io
import json
import sys
import tarfile
from http.server import BaseHTTPRequestHandler, HTTPServer

IP, PORT = sys.argv[1], int(sys.argv[2])
BASE = f"http://{IP}:{PORT}"
APP, CLIENT = "ptla_e2e", "ptlc_e2e"

SERVER = {
    "id": 5, "identifier": "srv5", "uuid": "u-5", "name": "Old World", "description": "from the panel",
    "limits": {"memory": 256, "disk": 1024, "cpu": 100}, "egg": 2, "nest": 1, "allocation": 21, "suspended": False,
    "container": {"startup_command": "tail -n +1 -f {{DATA_FILE}}", "image": "ghcr.io/pterodactyl/yolks:debian",
                  "environment": {"DATA_FILE": "data.txt", "P_SERVER_LOCATION": "x"}},
    "relationships": {"allocations": {"data": [{"attributes": {"id": 21, "port": 27000}}]}},
}
EGG = {"name": "Generic", "startup": "tail -n +1 -f {{DATA_FILE}}", "config": {"files": "{}", "stop": "^C"},
       "script": {"install": "", "container": "", "entry": ""}, "features": []}


def archive():
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as t:
        for name, body in {"data.txt": b"panel-data-ok\n", "world/level.dat": b"LVL"}.items():
            info = tarfile.TarInfo(name)
            info.size, info.uid, info.gid, info.mode = len(body), 988, 988, 0o644
            t.addfile(info, io.BytesIO(body))
    return buf.getvalue()


class H(BaseHTTPRequestHandler):
    def send(self, code, body, ctype="application/json"):
        b = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def key(self):
        return self.headers.get("Authorization", "").removeprefix("Bearer ")

    def route(self):
        p = self.path.split("?")[0]
        if p == "/download/archive.tar.gz":
            return self.send(200, archive(), "application/gzip")
        if p.startswith("/api/application/"):
            if self.key() != APP:
                return self.send(401, {"errors": [{"detail": "bad key"}]})
            if p == "/api/application/servers":
                return self.send(200, {"data": [{"attributes": SERVER}], "meta": {"pagination": {"total_pages": 1}}})
            if p == "/api/application/servers/5":
                return self.send(200, {"attributes": SERVER})
            if p == "/api/application/nests/1/eggs/2":
                return self.send(200, {"attributes": EGG})
        if p.startswith("/api/client/servers/srv5/"):
            if self.key() != CLIENT:
                return self.send(401, {"errors": [{"detail": "bad key"}]})
            tail = p.removeprefix("/api/client/servers/srv5/")
            if tail == "files/list":
                return self.send(200, {"data": [{"attributes": {"name": "data.txt"}}, {"attributes": {"name": "world"}}]})
            if tail == "files/compress":
                return self.send(200, {"attributes": {"name": "archive.tar.gz"}})
            if tail == "files/download":
                return self.send(200, {"attributes": {"url": BASE + "/download/archive.tar.gz"}})
            if tail in ("files/delete", "power"):
                return self.send(204, b"")
            if tail == "resources":
                return self.send(200, {"attributes": {"current_state": "offline"}})
        return self.send(404, {"errors": [{"detail": "not found " + p}]})

    do_GET = route
    do_POST = route

    def log_message(self, *a):
        pass


HTTPServer((IP, PORT), H).serve_forever()
