"""The model that runs inside the enclave.

The weights are part of the enclave image, so they are covered by PCR0 and cannot be swapped without
changing the measurement the manifest published. At start-up the service also hashes them and
refuses to run if the digest differs from the one baked into its config, which is the digest named in
the model.manifest on the log.

The inference engine is a plug-in. `RuleModel` is a deterministic stand-in so the whole path can be
tested; a real deployment supplies a model that runs on the enclave's CPU (Nitro Enclaves have no GPU
and no network), for example llama.cpp over weights baked into the image. That engine is NOT included here.
"""

from __future__ import annotations

import json
import re
from pathlib import Path
from typing import Protocol

from glassbox_provenance.cli_digest import digest_dir


class Model(Protocol):
    prompt_version: str

    def complete(self, system: str, user: str, schema: dict) -> str: ...


class RuleModel:
    """Finds 'N months behind' and similar in the applicant text. A stand-in, labelled as such."""

    prompt_version = "enclave-rule-v1"

    def complete(self, system: str, user: str, schema: dict) -> str:
        out: dict = {}
        if m := re.search(r"(\d+)\s+months?\s+(?:behind|late|overdue)", user, re.I):
            out["arrears_months"] = int(m.group(1))
        return json.dumps(out)


def verify_weights(weights_dir: Path, expected_digest: str) -> None:
    """Refuse to serve weights that are not the ones the manifest on the log names."""
    got = digest_dir(weights_dir)
    if got != expected_digest:
        raise SystemExit(f"weights in {weights_dir} hash to {got}, but the config names {expected_digest}: refusing to start")
