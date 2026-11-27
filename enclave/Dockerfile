# Enclave image for the Glassbox inference service. Build from the REPOSITORY ROOT:
#
#   docker build -f enclave/Dockerfile -t glassbox-enclave:latest .
#   nitro-cli build-enclave --docker-uri glassbox-enclave:latest --output-file glassbox-enclave.eif
#
# `nitro-cli build-enclave` prints PCR0, PCR1 and PCR2 for this exact image: those go into the model
# manifest's attestation_policy (see README.md). Any change to this file, the code, the weights or the
# base image changes PCR0, so a new image means a new manifest.
#
# NOT BUILT OR RUN HERE: no Docker daemon, Nitro hardware or nitro-cli was available. Whether this
# build is bit-for-bit reproducible (so that someone else can rebuild it and get the same PCR0) is
# UNTESTED; pin the base image by digest and the packages by hash before relying on that.
#
# TODO before a real build: replace the tag with `python:3.12-slim@sha256:<digest>` (pin by digest).
FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1

COPY provenance /src/provenance
COPY enclave /src/enclave
# Install from this repository's sources; use `--require-hashes` with a lock file for a reproducible build.
RUN pip install --no-cache-dir /src/provenance /src/enclave && rm -rf /src

# The weights are part of the image, hence measured into PCR0. models/<name>/ is a directory of files,
# whose digest (glassbox-provenance digest) is the one in the model manifest and in config.json.
COPY models/ /model/
COPY enclave/config.example.json /etc/glassbox-enclave.json

# An enclave has no network, no environment from the parent, and no way in except vsock.
CMD ["python", "-m", "glassbox_enclave.server"]
