"""Deterministic digest over a model weights directory."""

import hashlib
from pathlib import Path


def digest_dir(path: Path) -> str:
    """Deterministic digest over all files (sorted by relative path, name and content)."""
    h = hashlib.sha256()
    for f in sorted(p for p in path.rglob("*") if p.is_file()):
        rel = f.relative_to(path).as_posix().encode()
        h.update(len(rel).to_bytes(8, "big") + rel)
        with f.open("rb") as fh:
            for chunk in iter(lambda: fh.read(1 << 20), b""):
                h.update(chunk)
    return "sha256:" + h.hexdigest()
