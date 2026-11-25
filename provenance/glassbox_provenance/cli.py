"""glassbox-provenance CLI.

  glassbox-provenance digest <weights-dir>   print sha256 digest of model weights
  glassbox-provenance sign <manifest.json>   sign with OpenSSF model-signing (TODO)
"""

import hashlib
import sys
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


def main(argv: list[str] | None = None) -> int:
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) == 2 and argv[0] == "digest":
        print(digest_dir(Path(argv[1])))
        return 0
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main())
