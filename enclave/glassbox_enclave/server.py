"""Enclave entry point: serve length-prefixed JSON frames on a vsock port.

Frame = 4-byte big-endian length + JSON. The enclave has no network: its only peer is the parent
instance, reached over vsock (CID 3 is the parent; the enclave listens on VMADDR_CID_ANY).

Config (baked into the image as /etc/glassbox-enclave.json, because an enclave receives no environment):
  {"model_dir": "/model", "model_digest": "sha256:<hex>", "port": 5000}
"""

from __future__ import annotations

import json
import socket
import struct
import threading
from pathlib import Path

from .app import MAX_REQUEST, EnclaveApp
from .models import RuleModel, verify_weights

DEFAULT_PORT = 5000
CONFIG_PATH = Path("/etc/glassbox-enclave.json")


def read_frame(sock: socket.socket) -> bytes | None:
    head = _read_exact(sock, 4)
    if head is None:
        return None
    (n,) = struct.unpack(">I", head)
    if n > MAX_REQUEST:
        raise ValueError("frame too large")
    return _read_exact(sock, n)


def write_frame(sock: socket.socket, data: bytes) -> None:
    sock.sendall(struct.pack(">I", len(data)) + data)


def _read_exact(sock: socket.socket, n: int) -> bytes | None:
    buf = b""
    while len(buf) < n:
        chunk = sock.recv(n - len(buf))
        if not chunk:
            return None
        buf += chunk
    return buf


def serve(listener: socket.socket, app: EnclaveApp, stop: threading.Event | None = None) -> None:
    """Accept connections, one thread each; every connection carries any number of request frames."""

    def conn(c: socket.socket) -> None:
        with c:
            try:
                while (raw := read_frame(c)) is not None:
                    write_frame(c, app.handle_frame(raw))
            except (ValueError, OSError):
                pass

    listener.settimeout(0.5)
    while not (stop and stop.is_set()):
        try:
            c, _ = listener.accept()
        except socket.timeout:
            continue
        except OSError:
            return
        threading.Thread(target=conn, args=(c,), daemon=True).start()


def main() -> None:
    from .nsm import NSM

    cfg = json.loads(CONFIG_PATH.read_text())
    verify_weights(Path(cfg["model_dir"]), cfg["model_digest"])
    app = EnclaveApp(NSM(), RuleModel(), cfg["model_digest"])  # replace RuleModel with the real engine
    s = socket.socket(socket.AF_VSOCK, socket.SOCK_STREAM)
    s.bind((socket.VMADDR_CID_ANY, int(cfg.get("port", DEFAULT_PORT))))
    s.listen(16)
    print(f"enclave key {app.enclave_key} model {cfg['model_digest']}", flush=True)
    serve(s, app)


if __name__ == "__main__":
    main()
