"""glassbox-provenance CLI.

  digest <weights-dir>                               print the sha256 digest of model weights
  manifest <weights-dir> --model N --source S --license L [--parent D] [-o file]
                                                     write an unsigned model manifest
  sign <manifest.json> [-o file]                     sign a manifest (key: GLASSBOX_PUBLISHER_KEY)
  verify <manifest.json>                             check a signed manifest
  publish <manifest.json>                            append a model.manifest record to the log

Signing is ed25519 over the JCS of the manifest, not OpenSSF model-signing / Sigstore (not wired).
"""

from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

from .cli_digest import digest_dir
from .manifest import build_manifest, manifest_record, sign_manifest, verify_manifest
from .records import LogClient, Signer

__all__ = ["digest_dir", "main"]


def _charity() -> str:
    did = os.environ.get("CHARITY_DID")
    if not did and os.environ.get("GLASSBOX_DEV_KEYS") == "1":
        did = Signer.dev("charity").did
    if not did:
        raise SystemExit("CHARITY_DID is required")
    return did


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="glassbox-provenance", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    d = sub.add_parser("digest"); d.add_argument("weights", type=Path)
    m = sub.add_parser("manifest"); m.add_argument("weights", type=Path)
    m.add_argument("--model", required=True); m.add_argument("--source", required=True); m.add_argument("--license", required=True)
    m.add_argument("--parent"); m.add_argument("-o", "--out", type=Path)
    s = sub.add_parser("sign"); s.add_argument("manifest", type=Path); s.add_argument("-o", "--out", type=Path)
    v = sub.add_parser("verify"); v.add_argument("manifest", type=Path)
    pub = sub.add_parser("publish"); pub.add_argument("manifest", type=Path)
    args = p.parse_args(sys.argv[1:] if argv is None else argv)

    def emit(obj: dict, out: Path | None) -> None:
        text = json.dumps(obj, indent=2) + "\n"
        out.write_text(text) if out else sys.stdout.write(text)

    if args.cmd == "digest":
        print(digest_dir(args.weights))
    elif args.cmd == "manifest":
        emit(build_manifest(model=args.model, weights=args.weights, source=args.source, license=args.license, parent=args.parent), args.out)
    elif args.cmd == "sign":
        emit(sign_manifest(json.loads(args.manifest.read_text()), Signer.from_env("publisher")), args.out)
    elif args.cmd == "verify":
        ok = verify_manifest(json.loads(args.manifest.read_text()))
        print("signature verifies" if ok else "SIGNATURE DOES NOT VERIFY")
        return 0 if ok else 1
    elif args.cmd == "publish":
        rec = manifest_record(json.loads(args.manifest.read_text()), _charity(), Signer.from_env("publisher"))
        print(json.dumps(LogClient().append(rec)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
