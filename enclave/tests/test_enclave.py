"""The enclave service against a FAKE Nitro Secure Module (synthetic chain). A real enclave has not been run."""

import base64
import hashlib
import http.client
import json
import socket
import struct
import threading
import time

import pytest

from glassbox_enclave import nsm, proxy, server
from glassbox_enclave.app import EnclaveApp
from glassbox_enclave.models import RuleModel, verify_weights
from glassbox_provenance import nitro
from glassbox_provenance.manifest import attestation_policy, build_receipt, nitro_attestation, verify_nitro_receipt
from glassbox_provenance.nitro_testpki import TEST_ROOT_PEM, FakeNSM
from glassbox_provenance.records import Signer, sha256_hex

MODEL = "sha256:" + "a" * 64


def app_and_nsm():
    fake = FakeNSM()
    return EnclaveApp(fake, RuleModel(), MODEL), fake


def policy_for(fake):
    p = fake.pcrs
    return attestation_policy(pcr0=p[0].hex(), pcr1=p[1].hex(), pcr2=p[2].hex(), max_age_seconds=300)


def test_response_becomes_a_receipt_that_verifies():
    app, fake = app_and_nsm()
    r = app.infer({"system": "extract", "user": "<applicant_data>we are 3 months behind</applicant_data>", "schema": {}, "nonce": "0a0b0c"})
    assert json.loads(r["output"]) == {"arrears_months": 3}
    doc = base64.b64decode(r["attestation_b64"])
    # The document binds the output hash, the enclave key and the caller's nonce.
    call = fake.calls[0]
    assert call["user_data"] == hashlib.sha256(r["output"].encode()).digest() and call["public_key"] == app.public_key and call["nonce"] == b"\x0a\x0b\x0c"
    att, ref = nitro_attestation(document=doc, enclave_key=r["enclave_key"], enclave_sig=r["enclave_sig"], pcrs={i: v.hex() for i, v in fake.pcrs.items()})
    receipt = build_receipt(signer=Signer.dev("inference"), model_digest=MODEL, code_digest="sha256:" + "b" * 64, prompt_template_version=r["prompt_template_version"],
                            input_bytes=("extract\n<applicant_data>we are 3 months behind</applicant_data>").encode(), output_bytes=r["output"].encode(),
                            mode="aws-nitro", attestation=att, attestation_ref=ref)
    assert receipt["input_hash"] == r["input_hash"] and receipt["output_hash"] == r["output_hash"]
    s = verify_nitro_receipt(receipt, doc, now=int(time.time()), policy=policy_for(fake), root_pem=TEST_ROOT_PEM)
    assert s["receipt_checked"]
    assert nitro.verify_attestation(doc, now=int(time.time()), root_pem=TEST_ROOT_PEM, expect={"nonce_hex": "0a0b0c"})


def test_an_old_document_cannot_be_reattached_to_a_new_output():
    app, fake = app_and_nsm()
    a = app.infer({"system": "s", "user": "1 months behind"})
    b = app.infer({"system": "s", "user": "9 months behind"})
    old_doc = base64.b64decode(a["attestation_b64"])
    att, ref = nitro_attestation(document=old_doc, enclave_key=b["enclave_key"], enclave_sig=b["enclave_sig"], pcrs={i: v.hex() for i, v in fake.pcrs.items()})
    receipt = build_receipt(signer=Signer.dev("inference"), model_digest=MODEL, code_digest="sha256:" + "b" * 64, prompt_template_version="v",
                            input_bytes=b"s\n9 months behind", output_bytes=b["output"].encode(),
                            mode="aws-nitro", attestation=att, attestation_ref=ref)
    with pytest.raises(nitro.AttestError) as e:
        verify_nitro_receipt(receipt, old_doc, now=int(time.time()), policy=policy_for(fake), root_pem=TEST_ROOT_PEM)
    assert e.value.code == "user_data_mismatch"


def test_each_enclave_has_its_own_key_and_bad_requests_are_answered():
    a1, _ = app_and_nsm()
    a2, _ = app_and_nsm()
    assert a1.enclave_key != a2.enclave_key
    for bad, msg in ((b"not json", "not JSON"), (b"[]", "JSON object"), (json.dumps({"system": 1, "user": "x"}).encode(), "strings"),
                     (json.dumps({"system": "s", "user": "u", "nonce": "zz"}).encode(), "hex"),
                     (json.dumps({"system": "s", "user": "u", "nonce": "00" * 65}).encode(), "1 to 64")):
        out = json.loads(a1.handle_frame(bad))
        assert out["ok"] is False and msg in out["error"]
    assert json.loads(a1.handle_frame(b'{"op":"health"}'))["enclave_key"] == a1.enclave_key

    class Broken:
        def attest(self, **_):
            raise nsm.NSMError("secret internal detail")

    out = json.loads(EnclaveApp(Broken(), RuleModel(), MODEL).handle_frame(b'{"system":"s","user":"u"}'))
    assert out == {"ok": False, "error": "inference failed: NSMError"}  # no internals leak to the parent


def tcp_pair(app):
    ls = socket.socket()
    ls.bind(("127.0.0.1", 0))
    ls.listen(4)
    stop = threading.Event()
    t = threading.Thread(target=server.serve, args=(ls, app, stop), daemon=True)
    t.start()
    return ls, stop, t


def test_frames_and_the_http_proxy_over_a_socket():
    app, fake = app_and_nsm()
    ls, stop, t = tcp_pair(app)
    port = ls.getsockname()[1]
    connect = lambda: socket.create_connection(("127.0.0.1", port))  # noqa: E731  (stands in for vsock)
    srv = proxy.serve(connect, port=0)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        c = http.client.HTTPConnection("127.0.0.1", srv.server_address[1], timeout=10)
        c.request("POST", "/infer", json.dumps({"system": "s", "user": "4 months behind"}))
        r = c.getresponse()
        body = json.loads(r.read())
        assert r.status == 200 and body["ok"] and json.loads(body["output"]) == {"arrears_months": 4}
        c.request("GET", "/healthz")
        assert json.loads(c.getresponse().read())["enclave_key"] == app.enclave_key
        c.request("POST", "/infer", json.dumps({"system": 5, "user": "x"}))
        r = c.getresponse()
        r.read()
        assert r.status == 422
        c.request("POST", "/elsewhere", "{}")
        r = c.getresponse()
        r.read()
        assert r.status == 404
    finally:
        srv.shutdown()
        stop.set()
        ls.close()
    # With the enclave gone the proxy says so plainly.
    srv2 = proxy.serve(connect, port=0)
    threading.Thread(target=srv2.serve_forever, daemon=True).start()
    try:
        c = http.client.HTTPConnection("127.0.0.1", srv2.server_address[1], timeout=10)
        c.request("GET", "/healthz")
        r = c.getresponse()
        assert r.status == 502 and b"not reachable" in r.read()
    finally:
        srv2.shutdown()


def test_nsm_wire_format():
    req = nitro.cbor_decode(nsm.attestation_request(b"ud", None, b"pk"))
    assert req == {"Attestation": {"user_data": b"ud", "nonce": None, "public_key": b"pk"}}
    doc = b"\xd2\x84" + b"x" * 10
    assert nsm.parse_attestation_response(nitro.cbor_encode({"Attestation": {"document": doc}})) == doc
    with pytest.raises(nsm.NSMError, match="InvalidArgument"):
        nsm.parse_attestation_response(nitro.cbor_encode({"Error": "InvalidArgument"}))
    with pytest.raises(nsm.NSMError):
        nsm.parse_attestation_response(b"\xff")
    with pytest.raises(nsm.NSMError, match="at most"):
        nsm.attestation_request(b"x" * 1025, None, None)
    if struct.calcsize("P") == 8:
        assert nsm.NSM_IOCTL == 0xC0200A00  # _IOWR(0x0A, 0, 32-byte struct), as in the NSM driver


def test_weights_must_match_the_digest_on_the_log(tmp_path):
    from glassbox_provenance.cli_digest import digest_dir

    (tmp_path / "w.bin").write_bytes(b"weights")
    verify_weights(tmp_path, digest_dir(tmp_path))
    with pytest.raises(SystemExit, match="refusing to start"):
        verify_weights(tmp_path, MODEL)
