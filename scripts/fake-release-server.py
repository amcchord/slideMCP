#!/usr/bin/env python3
"""Serve a fake GitHub Releases tree on 127.0.0.1 for the installer tests.

Usage: fake-release-server.py ROOT PORT_FILE

Mirrors the two URL shapes install.sh and install.ps1 use, relative to
SLIDE_RELEASE_BASE_URL (normally https://github.com/amcchord/slideMCP/releases):

  /latest                  302 -> /tag/<tag>, where <tag> is the content of
                           ROOT/LATEST (404 when that file does not exist)
  /tag/<tag>               200, a stand-in for the release page
  /download/<tag>/<asset>  static file ROOT/download/<tag>/<asset>

Any other file under ROOT is served as-is (the tests also publish
install.ps1 there so `irm <url> | iex` can be exercised verbatim). The port
is chosen by the OS and written to PORT_FILE once the server is listening.
Standard library only; Python 3.7+.
"""

import functools
import http.server
import os
import sys


class ReleaseHandler(http.server.SimpleHTTPRequestHandler):
    extensions_map = dict(
        http.server.SimpleHTTPRequestHandler.extensions_map,
        **{".ps1": "text/plain; charset=utf-8", ".sh": "text/plain; charset=utf-8"},
    )

    def _route(self):
        path = self.path.split("?", 1)[0].rstrip("/")
        if path == "/latest":
            latest = os.path.join(self.directory, "LATEST")
            if not os.path.isfile(latest):
                self.send_error(404)
                return True
            with open(latest, encoding="utf-8") as handle:
                tag = handle.read().strip()
            host = self.headers.get("Host") or "127.0.0.1"
            self.send_response(302)
            self.send_header("Location", "http://%s/tag/%s" % (host, tag))
            self.send_header("Content-Length", "0")
            self.end_headers()
            return True
        if path.startswith("/tag/"):
            body = b"<!doctype html><title>fake release page</title>\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if self.command == "GET":
                self.wfile.write(body)
            return True
        return False

    def do_GET(self):
        if not self._route():
            super().do_GET()

    def do_HEAD(self):
        if not self._route():
            super().do_HEAD()

    def log_message(self, *args):
        pass


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: fake-release-server.py ROOT PORT_FILE")
    root, port_file = sys.argv[1], sys.argv[2]
    handler = functools.partial(ReleaseHandler, directory=root)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    tmp = port_file + ".tmp"
    with open(tmp, "w", encoding="ascii") as handle:
        handle.write(str(server.server_address[1]))
    os.replace(tmp, port_file)
    server.serve_forever()


if __name__ == "__main__":
    main()
