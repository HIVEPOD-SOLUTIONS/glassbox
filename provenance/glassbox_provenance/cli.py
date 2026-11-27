"""glassbox-provenance CLI.

  digest <weights-dir>                               print the sha256 digest of model weights
  manifest <weights-dir> --model N --source S --license L [--parent D] [-o file]
           [--enclave-measurements nitro-build.json [--max-age-seconds N]]
                                                     write an unsigned model manifest; with the JSON that
                                                     `nitro-cli build-enclave` printed, it names the AWS Nitro
                                                     enclave image (PCR0, PCR1, PCR2) allowed to serve the model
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
from .manifest import attestation_policy, build_manifest, manifest_record, sign_manifest, verify_manifest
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
    m.add_argument("--enclave-measurements", type=Path, help="JSON printed by `nitro-cli build-enclave` (has Measurements.PCR0..PCR2)")
    m.add_argument("--max-age-seconds", type=int, default=3600, help="how old an attestation document may be when a receipt is made")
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
        policy = None
        if args.enclave_measurements:
            text = args.enclave_measurements.read_text()
            # nitro-cli prints "Enclave Image successfully created." before the JSON.
            meas = json.loads(text[text.index("{"):]).get("Measurements", {}) if "{" in text else {}
            policy = attestation_policy(pcr0=str(meas.get("PCR0", "")).lower(), pcr1=str(meas.get("PCR1", "")).lower(),
                                        pcr2=str(meas.get("PCR2", "")).lower(), max_age_seconds=args.max_age_seconds)
        emit(build_manifest(model=args.model, weights=args.weights, source=args.source, license=args.license, parent=args.parent,
                            attestation_policy=policy), args.out)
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
