"""Which AWS region the Python boto3 clients use.

The Go services (and most AWS SDKs) read AWS_REGION; boto3 reads only AWS_DEFAULT_REGION. A server that sets AWS_REGION, as this one does for the Go services,
would otherwise make every Python client fail with "You must specify a region" before any check of ours runs. So the clients are told the region explicitly:
AWS_REGION first, then AWS_DEFAULT_REGION, and with neither boto3 falls back to its own config files as before.
"""

from __future__ import annotations

import os
from typing import Mapping


def aws_region(env: Mapping[str, str] | None = None) -> str | None:
    env = os.environ if env is None else env
    for var in ("AWS_REGION", "AWS_DEFAULT_REGION"):
        v = (env.get(var) or "").strip()
        if v:
            return v
    return None
