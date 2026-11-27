"""Parent-instance proxy: HTTP on localhost to the enclave over vsock.

    POST /infer    {"system","user","schema","nonce"?}  ->  the enclave's JSON response
    GET  /healthz                                        ->  the enclave's key and model digest

It is a dumb pipe. It holds no secret and verifies nothing: a compromised parent can drop or delay
requests but cannot forge an output that verifies (it has no enclave key) or re-attach a document to
another output. Bind it to 127.0.0.1; put TLS and auth in front of it if other hosts call it.
"""

from __future__ import annotations

import json
import socket
import struct
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Callable

from .app import MAX_REQUEST
from .server import read_frame, write_frame

Connect = Callable[[], socket.socket]


def vsock_connect(cid: int, port: int) -> Connect:
    def connect() -> socket.socket:
        s = socket.socket(socket.AF_VSOCK, socket.SOCK_STREAM)
        s.settimeout(120)
        s.connect((cid, port))
        return s

    return connect


def make_handler(connect: Connect):
    class Handler(BaseHTTPRequestHandler):
        def _send(self, code: int, body: bytes) -> None:
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def _ask(self, frame: bytes) -> tuple[int, bytes]:
            try:
                with connect() as s:
                    write_frame(s, frame)
                    resp = read_frame(s)
            except (OSError, ValueError, struct.error):
                return 502, b'{"ok":false,"error":"the enclave is not reachable"}'
            if resp is None:
                return 502, b'{"ok":false,"error":"the enclave closed the connection"}'
            ok = json.loads(resp).get("ok") is True
            return (200 if ok else 422), resp

        def do_GET(self):  # noqa: N802
            if self.path != "/healthz":
                return self._send(404, b'{"error":"not found"}')
            self._send(*self._ask(b'{"op":"health"}'))

        def do_POST(self):  # noqa: N802
            if self.path != "/infer":
                return self._send(404, b'{"error":"not found"}')
            n = int(self.headers.get("Content-Length") or 0)
            if n <= 0 or n > MAX_REQUEST:
                return self._send(413, b'{"ok":false,"error":"request size not accepted"}')
            self._send(*self._ask(self.rfile.read(n)))

        def log_message(self, *_):  # keep request bodies (applicant text) out of logs
            pass

    return Handler


def serve(connect: Connect, host: str = "127.0.0.1", port: int = 8088) -> ThreadingHTTPServer:
    return ThreadingHTTPServer((host, port), make_handler(connect))


def main() -> None:
    import os

    cid, vport = int(os.environ.get("ENCLAVE_CID", "16")), int(os.environ.get("ENCLAVE_PORT", "5000"))
    srv = serve(vsock_connect(cid, vport), os.environ.get("PROXY_HOST", "127.0.0.1"), int(os.environ.get("PROXY_PORT", "8088")))
    srv.serve_forever()


if __name__ == "__main__":
    main()
