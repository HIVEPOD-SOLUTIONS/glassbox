"""The aws-nitro model path, against a fake enclave (FakeNSM, synthetic chain) and a fake API."""

import json
import sys
from pathlib import Path

import httpx
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "enclave"))

from glassbox_agents.model import AwsNitroModel, HeuristicExtractor, ReceiptSink  # noqa: E402
from glassbox_enclave.app import EnclaveApp  # noqa: E402
from glassbox_enclave.models import RuleModel  # noqa: E402
from glassbox_provenance.nitro_testpki import TEST_ROOT_PEM, FakeNSM  # noqa: E402
from glassbox_provenance.records import Signer, verify_record  # noqa: E402

MODEL = "sha256:" + "a" * 64


class Rig:
    def __init__(self, tamper=None, api_status=201):
        self.enclave = EnclaveApp(FakeNSM(), RuleModel(), MODEL)
        self.uploads, self.receipts, self.tamper, self.api_status = [], [], tamper, api_status

    def handler(self, req: httpx.Request) -> httpx.Response:
        if req.method == "POST" and req.url.path == "/infer":
            out = self.enclave.infer(json.loads(req.content))
            if self.tamper:
                out = self.tamper(out)
            return httpx.Response(200, json=out)
        if req.method == "PUT" and req.url.path == "/internal/attestations":
            self.uploads.append(req.content)
            return httpx.Response(self.api_status, json={"error": "no thanks"} if self.api_status >= 400 else {})
        if req.method == "POST" and req.url.path == "/internal/receipts":
            self.receipts.append(json.loads(req.content))
            return httpx.Response(self.api_status, json={"index": 7, "leaf_hash": "x"} if self.api_status < 400 else {"error": "pcr_mismatch: wrong image"})
        return httpx.Response(404)

    def model(self, root=TEST_ROOT_PEM):
        m = AwsNitroModel("http://enclave", "m", MODEL, "http://api", "tok", root)
        m._http = httpx.Client(transport=httpx.MockTransport(self.handler))
        return m


def sink(monkeypatch, rig):
    monkeypatch.setattr(httpx, "post", lambda url, **kw: httpx.Client(transport=httpx.MockTransport(rig.handler)).post(url, **kw))
    inf = Signer.dev("inference")

    class L:  # the log must not be used for aws-nitro receipts
        def append(self, rec):
            raise AssertionError("an aws-nitro receipt must go through the API")

    return ReceiptSink(L(), Signer.dev("charity").did, inf, "http://api", "tok")


def test_attested_answer_uploads_the_document_and_makes_an_aws_nitro_receipt(monkeypatch):
    rig = Rig()
    m = rig.model()
    out = m.complete("extract", "<applicant_data>2 months behind</applicant_data>", {})
    assert json.loads(out) == {"arrears_months": 2} and len(rig.uploads) == 1
    receipt, res = sink(monkeypatch, rig).record(m, "case_1", "extract", "<applicant_data>2 months behind</applicant_data>", out)
    assert res["index"] == 7 and receipt["mode"] == "aws-nitro"
    rec = rig.receipts[0]
    assert rec["type"] == "inference.receipt" and verify_record(rec) and rec["body"]["attestation_ref"] == receipt["attestation_ref"]
    assert rec["body"]["attestation"]["digest"] == receipt["attestation"]["digest"] and len(json.dumps(rec).encode()) < 3000  # the 4 KB document is not inside


def test_a_forged_or_altered_answer_is_refused():
    for tamper, why in ((lambda o: {**o, "output": '{"arrears_months": 99}'}, "does not match"),
                        (lambda o: {**o, "model_digest": "sha256:" + "9" * 64}, "does not match")):
        with pytest.raises(RuntimeError, match=why):
            Rig(tamper).model().complete("s", "u 2 months behind", {})
    # An attestation signed by a chain the client does not trust (the default is the AWS root).
    with pytest.raises(RuntimeError, match="chain_root_mismatch"):
        Rig().model(root=None).complete("s", "u", {})


def test_api_refusals_are_raised_not_hidden(monkeypatch):
    rig = Rig(api_status=422)
    with pytest.raises(RuntimeError, match="refused the attestation document"):
        rig.model().complete("s", "u", {})
    rig = Rig()
    m = rig.model()
    out = m.complete("s", "u 1 months behind", {})
    rig.api_status = 422
    with pytest.raises(RuntimeError, match="refused the hardware-attested receipt: pcr_mismatch"):
        sink(monkeypatch, rig).record(m, "case_1", "s", "u 1 months behind", out)


def test_other_models_stay_unattested_and_the_switch_is_explicit(monkeypatch):
    monkeypatch.delenv("MODEL_BACKEND", raising=False)
    assert AwsNitroModel.from_env() is None
    monkeypatch.setenv("MODEL_BACKEND", "aws-nitro")
    monkeypatch.setenv("MODEL_DIGEST", MODEL)
    m = AwsNitroModel.from_env()
    assert m is not None and m.root_pem is None  # AWS root by default
    monkeypatch.setenv("ATTEST_TEST_ROOT_PEM", TEST_ROOT_PEM)
    assert AwsNitroModel.from_env().root_pem == TEST_ROOT_PEM
    monkeypatch.setenv("GLASSBOX_ENV", "production")
    with pytest.raises(RuntimeError, match="production"):
        AwsNitroModel.from_env()
    assert not hasattr(HeuristicExtractor(), "attestation_for")  # heuristic receipts: unchanged path
