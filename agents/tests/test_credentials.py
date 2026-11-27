import httpx
import pytest

from glassbox_agents import credentials
from glassbox_agents.gateway import GatewayClient, GatewayDenied
from glassbox_provenance import secretstore as ss

SM = {"GLASSBOX_SECRETS_PROVIDER": "aws-secretsmanager"}
TOKEN = "BISCUIT-TOKEN-never-leak"


class FakeSecrets:
    def __init__(self, **values):
        self.values, self.calls = dict(values), {}

    def get_secret_string(self, secret_id):
        self.calls[secret_id] = self.calls.get(secret_id, 0) + 1
        if secret_id not in self.values:
            raise ss.SecretsError(f"ResourceNotFoundException {secret_id}")
        return self.values[secret_id]


def test_dev_defaults_unchanged():
    seed = {"intake": {"token": "seed-tok"}}
    assert credentials.agent_token("intake", {}, seed=seed).value() == "seed-tok"
    assert credentials.agent_token("intake", {"GLASSBOX_INTAKE_TOKEN": "env-tok"}, seed=seed).value() == "env-tok"
    with pytest.raises(ss.SecretsError, match="GLASSBOX_PAYOUT_TOKEN"):
        credentials.agent_token("payout", {}, seed=seed)
    assert credentials.internal_token({"INTERNAL_TOKEN": "t"}).value() == "t"
    assert credentials.internal_token({}, default="dev-internal-token").value() == "dev-internal-token"


def test_agent_token_from_secrets_manager_and_refusals():
    c = FakeSecrets(sm_intake=TOKEN)
    env = {**SM, "GLASSBOX_INTAKE_TOKEN_SECRET_ID": "sm_intake"}
    s = credentials.agent_token("intake", env, c, seed={"intake": {"token": "from-file"}})
    assert s.value() == TOKEN  # the seed file is not consulted

    with pytest.raises(ss.SecretsError, match="GLASSBOX_INTAKE_TOKEN is set") as e:
        credentials.agent_token("intake", {**env, "GLASSBOX_INTAKE_TOKEN": TOKEN}, c)
    assert TOKEN not in str(e.value)
    with pytest.raises(ss.SecretsError, match="GLASSBOX_PAYOUT_TOKEN_SECRET_ID is not set"):
        credentials.agent_token("payout", SM, c)
    with pytest.raises(ss.SecretsError, match="SEED_FILE is set"):
        credentials.agent_token("intake", {**env, "SEED_FILE": "secrets/seed.json"}, c)
    with pytest.raises(ss.SecretsError, match="GLASSBOX_INTAKE_TOKEN_SECRET_ID is set"):  # id without the provider
        credentials.agent_token("intake", {"GLASSBOX_INTAKE_TOKEN_SECRET_ID": "x"}, c)


def test_internal_token_from_secrets_manager():
    c = FakeSecrets(tok="internal-1\n")
    env = {**SM, "INTERNAL_TOKEN_SECRET_ID": "tok"}
    assert credentials.internal_token(env, c).value() == "internal-1"
    with pytest.raises(ss.SecretsError, match="INTERNAL_TOKEN is set"):
        credentials.internal_token({**env, "INTERNAL_TOKEN": "plain"}, c)


def test_load_seed_is_skipped_with_the_provider(tmp_path):
    f = tmp_path / "seed.json"
    f.write_text('{"intake": {"token": "t"}}')
    assert credentials.load_seed({"SEED_FILE": str(f)}) == {"intake": {"token": "t"}}
    assert credentials.load_seed({"SEED_FILE": str(tmp_path / "none.json")}) is None
    assert credentials.load_seed(SM) is None  # never read


def test_gateway_client_follows_a_rotated_token_and_does_not_loop():
    c = FakeSecrets(sm_intake="old-token")
    secret = credentials.agent_token("intake", {**SM, "GLASSBOX_INTAKE_TOKEN_SECRET_ID": "sm_intake"}, c)
    seen = []
    accepted = ["new-token"]

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request.headers["authorization"])
        if request.headers["authorization"].removeprefix("Biscuit ") not in accepted:
            return httpx.Response(401, json={"error": "denied: bad token"})
        return httpx.Response(200, json={"ok": True})

    gw = GatewayClient(secret, "http://gateway.test")
    gw._http = httpx.Client(transport=httpx.MockTransport(handler))
    c.values["sm_intake"] = "new-token"  # rotated in Secrets Manager
    assert gw.call("sms", "sms.send", {}) == {"ok": True}
    assert seen == ["Biscuit old-token", "Biscuit new-token"]

    # A token that is simply wrong is refused after at most one retry (rate limited), not looped.
    accepted.clear()
    seen.clear()
    with pytest.raises(GatewayDenied):
        gw.call("sms", "sms.send", {})
    assert len(seen) <= 2


def test_plain_string_token_still_works():
    gw = GatewayClient("plain")
    seen = []
    gw._http = httpx.Client(transport=httpx.MockTransport(lambda r: (seen.append(r.headers["authorization"]), httpx.Response(200, json={}))[1]))
    gw.call("s", "t", {})
    assert seen == ["Biscuit plain"]
