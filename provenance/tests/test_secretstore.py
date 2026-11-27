import logging

import pytest
from fakes import FakeSecrets

from glassbox_provenance import secretstore as ss
from glassbox_provenance.records import LogClient

SM = {"GLASSBOX_SECRETS_PROVIDER": "aws-secretsmanager"}
VALUE = "tok-VALUE-never-leak-1"


def test_dev_default_is_the_environment():
    assert ss.resolve("INTERNAL_TOKEN", {"INTERNAL_TOKEN": "dev"}).value() == "dev"
    assert ss.resolve("INTERNAL_TOKEN", {}).value() == ""
    assert ss.resolve("INTERNAL_TOKEN", {}, default="dev-internal-token").value() == "dev-internal-token"


def test_provider_values():
    assert not ss.selected({}) and not ss.selected({"GLASSBOX_SECRETS_PROVIDER": "local"}) and ss.selected(SM)
    with pytest.raises(ss.SecretsError, match="must be"):
        ss.selected({"GLASSBOX_SECRETS_PROVIDER": "vault"})


def test_refusal_rules_never_echo_values():
    c = FakeSecrets()
    c.values["id"] = VALUE
    with pytest.raises(ss.SecretsError, match="INTERNAL_TOKEN is set") as e:
        ss.resolve("INTERNAL_TOKEN", {**SM, "INTERNAL_TOKEN": VALUE, "INTERNAL_TOKEN_SECRET_ID": "id"}, c)
    assert VALUE not in str(e.value)
    with pytest.raises(ss.SecretsError, match="INTERNAL_TOKEN_SECRET_ID is not set"):
        ss.resolve("INTERNAL_TOKEN", SM, c)
    # Optional secrets may be absent, but a plaintext one is still refused.
    assert ss.resolve("SMS_KEY", SM, c, required=False).value() == ""
    with pytest.raises(ss.SecretsError):
        ss.resolve("SMS_KEY", {**SM, "SMS_KEY": "k"}, c, required=False)
    # The id without the provider.
    with pytest.raises(ss.SecretsError, match="INTERNAL_TOKEN_SECRET_ID is set"):
        ss.resolve("INTERNAL_TOKEN", {"INTERNAL_TOKEN_SECRET_ID": "id"}, c)
    # Empty and missing secrets, outage at startup.
    c.values["empty"] = " \n"
    with pytest.raises(ss.SecretsError, match="empty"):
        ss.resolve("INTERNAL_TOKEN", {**SM, "INTERNAL_TOKEN_SECRET_ID": "empty"}, c)
    with pytest.raises(ss.SecretsError, match="absent"):
        ss.resolve("INTERNAL_TOKEN", {**SM, "INTERNAL_TOKEN_SECRET_ID": "absent"}, c)


def test_value_trimmed_cached_and_rotates():
    c = FakeSecrets()
    c.values["id"] = VALUE + "\n"
    now = [0.0]
    s = ss.Secret("INTERNAL_TOKEN", secret_id="id", client=c, ttl=300, min_fail_interval=10, clock=lambda: now[0])
    assert s.value() == VALUE
    for _ in range(20):
        s.value()
    assert c.calls["id"] == 1
    # Rotation: held until the TTL, then picked up.
    c.values["id"] = "new"
    assert s.value() == VALUE
    now[0] = 301
    assert s.value() == "new" and c.calls["id"] == 2


def test_refresh_on_failure_is_rate_limited():
    c = FakeSecrets()
    c.values["id"] = "old"
    now = [0.0]
    s = ss.Secret("INTERNAL_TOKEN", secret_id="id", client=c, min_fail_interval=10, clock=lambda: now[0])
    c.values["id"] = "new"
    assert s.refresh_on_failure() and s.value() == "new"
    c.values["id"] = "newer"
    now[0] = 9
    assert not s.refresh_on_failure() and s.value() == "new"
    now[0] = 11
    assert s.refresh_on_failure() and s.value() == "newer"
    assert not ss.Secret("X", "static").refresh_on_failure()


def test_outage_keeps_value_and_leaks_nothing(caplog):
    c = FakeSecrets()
    c.values["id"] = VALUE
    now = [0.0]
    s = ss.Secret("INTERNAL_TOKEN", secret_id="id", client=c, ttl=1, clock=lambda: now[0])
    c.error = ss.SecretsError("AccessDeniedException")
    now[0] = 5
    with caplog.at_level(logging.WARNING):
        assert s.value() == VALUE  # stale value keeps working through an outage
        assert not s.refresh_on_failure()
    assert VALUE not in caplog.text
    with pytest.raises(ss.SecretsError) as e:
        s.refresh()
    assert VALUE not in str(e.value)


def test_boto3_adapter_with_a_stub():
    class Stub:
        def __init__(self, out):
            self.out, self.kw = out, None

        def get_secret_value(self, **kw):
            self.kw = kw
            if isinstance(self.out, Exception):
                raise self.out
            return self.out

    st = Stub({"SecretString": "v"})
    assert ss.Boto3SecretsClient(st).get_secret_string("arn:x") == "v" and st.kw == {"SecretId": "arn:x"}
    with pytest.raises(ss.SecretsError, match="binary"):
        ss.Boto3SecretsClient(Stub({"SecretBinary": b"x"})).get_secret_string("a")
    with pytest.raises(ss.SecretsError, match="AccessDenied"):
        ss.Boto3SecretsClient(Stub(RuntimeError("AccessDeniedException"))).get_secret_string("a")


def test_log_client_follows_a_rotated_internal_token(monkeypatch):
    import httpx

    c = FakeSecrets()
    c.values["tok"] = "old"
    ss.set_default_client(c)
    try:
        for k, v in {**SM, "INTERNAL_TOKEN_SECRET_ID": "tok"}.items():
            monkeypatch.setenv(k, v)
        monkeypatch.delenv("INTERNAL_TOKEN", raising=False)
        seen = []

        def handler(request: httpx.Request) -> httpx.Response:
            seen.append(request.headers.get("authorization"))
            if request.headers.get("authorization") != "Bearer new":
                return httpx.Response(401, text="unauthorized")
            return httpx.Response(201, json={"index": 1})

        lc = LogClient("http://log.test")
        lc.http = httpx.Client(transport=httpx.MockTransport(handler))
        assert lc.token == "old"
        c.values["tok"] = "new"  # rotated; the process has not restarted
        assert lc.append({"x": 1}) == {"index": 1}
        assert seen == ["Bearer old", "Bearer new"]
    finally:
        ss.set_default_client(None)


def test_log_client_dev_default_unchanged(monkeypatch):
    monkeypatch.delenv("GLASSBOX_SECRETS_PROVIDER", raising=False)
    monkeypatch.setenv("INTERNAL_TOKEN", "dev-tok")
    assert LogClient("http://x").token == "dev-tok"
    assert LogClient("http://x", token="explicit").token == "explicit"
