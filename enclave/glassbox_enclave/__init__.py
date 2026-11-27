"""Reference AWS Nitro Enclaves inference service. See enclave/README.md and docs/attestation.md.

STATUS: written and unit-tested against a fake Nitro Secure Module. It has never run inside a real
enclave: nothing in this repository could start one. /dev/nsm, vsock and `nitro-cli` behaviour is
implemented from AWS's public documentation and source and is unconfirmed on real hardware.
"""
