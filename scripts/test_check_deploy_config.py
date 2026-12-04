"""Tests for scripts/check-deploy-config.py. Run: python3 -m unittest scripts/test_check_deploy_config.py"""
import contextlib
import copy
import io
import importlib.util
import pathlib
import sys
import unittest

import yaml

_spec = importlib.util.spec_from_file_location("check_deploy_config", pathlib.Path(__file__).with_name("check-deploy-config.py"))
cdc = importlib.util.module_from_spec(_spec)
sys.modules["check_deploy_config"] = cdc
_spec.loader.exec_module(cdc)

ARN = "arn:aws:iam::123456789012:role/glassbox-"
SID = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:glassbox/prod/"

CONFIG = {
    "STAFF_AUTH": "passkey", "WEBAUTHN_RP_ID": "charity.org", "WEBAUTHN_ORIGINS": "https://app.charity.org",
    "GLASSBOX_SECRETS_PROVIDER": "aws-secretsmanager",
    "INTERNAL_TOKEN_SECRET_ID": SID + "internal-token-AbCdEf", "STAFF_TOKEN_SECRET_ID": SID + "staff-token-AbCdEf",
    "DATABASE_URL_SECRET_ID": SID + "database-url-AbCdEf", "PAYOUT_TOKEN_SECRET_ID": SID + "payout-token-AbCdEf",
    "GLASSBOX_KEY_PROVIDER": "aws-kms", "AWS_REGION": "eu-west-1",
    **{f"GLASSBOX_{r}_KMS_KEY": f"alias/glassbox-{r.lower()}" for r in ("LOG", "API", "RULES", "GATEWAY", "ANCHOR", "PAYOUT", "CHARITY", "VAULT")},
    "GLASSBOX_CHARITY_SEED_CIPHERTEXT": "Y2lwaGVy", "GLASSBOX_VAULT_KEY_CIPHERTEXT": "Y2lwaGVy",
    "LOG_ALLOWED_SIGNERS": "did:key:z1=case.decision", "LOG_SIGNER_DID": "did:key:z2", "CHARITY_DID": "did:key:z3",
    "PAYOUT_RAIL": "simulated", "ANCHOR_CHAIN": "mock", "VALKEY_ENABLED": "0", "NATS_ENABLED": "0",
}


def deployment(name, sa):
    spec = {"containers": [{"name": name, "image": f"ghcr.io/glassbox/{name}:1.0.0", "envFrom": [{"configMapRef": {"name": "glassbox-config"}}]}]}
    if sa:
        spec["serviceAccountName"] = sa
    return {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": name}, "spec": {"template": {"spec": spec}}}


def good():
    """A minimal manifest that should have no FAIL."""
    docs = [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "glassbox-config"}, "data": dict(CONFIG)}]
    for n in ("api", "gateway"):
        docs.append(deployment(n, f"glassbox-{n}"))
        docs.append({"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": f"glassbox-{n}", "annotations": {"eks.amazonaws.com/role-arn": ARN + n}},
                     "automountServiceAccountToken": False})
        docs.append({"apiVersion": "v1", "kind": "Service", "metadata": {"name": n}, "spec": {"ports": [{"port": 80}]}})
    docs.append(deployment("web", None))
    docs.append({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": {"name": "default-deny"}, "spec": {"podSelector": {}, "policyTypes": ["Ingress", "Egress"]}})
    docs.append({"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": {"name": "i"}, "spec": {
        "tls": [{"hosts": ["app.charity.org"]}],
        "rules": [{"host": "api.charity.org", "http": {"paths": [{"path": "/v1", "pathType": "Prefix", "backend": {"service": {"name": "api"}}}]}}]}})
    return docs


def run(docs, files=()):
    return cdc.run_checks(copy.deepcopy(docs), list(files))


def cfg(docs):
    return docs[0]["data"]


def statuses(results, check):
    return [r.status for r in results if r.check == check]


def fails(results):
    return [r.check for r in results if r.status == cdc.FAIL]


class GoodManifest(unittest.TestCase):
    def test_no_failures(self):
        self.assertEqual(fails(run(good())), [])

    def test_table_and_exit_code(self):
        self.assertIn("0 FAIL", cdc.render_table(run(good())))


class Placeholders(unittest.TestCase):
    def test_each_placeholder_is_reported(self):
        for p in cdc.PLACEHOLDERS:
            d = good()
            cfg(d)["CORS_ORIGIN"] = f"https://{p}"
            self.assertIn(f"placeholder {p}", fails(run(d)), p)

    def test_placeholder_in_env_file(self):
        self.assertIn("placeholder REPLACE", fails(run(good(), [{"DATABASE_URL": "REPLACE"}])))

    def test_service_account_placeholder(self):
        d = good()
        d[2]["metadata"]["annotations"]["eks.amazonaws.com/role-arn"] = "arn:aws:iam::<ACCOUNT_ID>:role/glassbox-api"
        r = run(d)
        self.assertIn("ServiceAccount role-arn", fails(r))
        self.assertIn("placeholder <ACCOUNT_ID>", fails(r))


class ProductionMode(unittest.TestCase):
    def test_dev_keys(self):
        d = good()
        cfg(d)["GLASSBOX_DEV_KEYS"] = "1"
        self.assertIn("GLASSBOX_DEV_KEYS", fails(run(d)))

    def test_staff_auth_token(self):
        d = good()
        cfg(d)["STAFF_AUTH"] = "token"
        self.assertIn("STAFF_AUTH", fails(run(d)))

    def test_passkey_needs_host_and_https(self):
        d = good()
        del cfg(d)["WEBAUTHN_RP_ID"]
        self.assertIn("WEBAUTHN_RP_ID / ORIGINS", fails(run(d)))
        d = good()
        cfg(d)["WEBAUTHN_ORIGINS"] = "http://app.charity.org"
        self.assertIn("WEBAUTHN_ORIGINS", fails(run(d)))
        d = good()
        cfg(d)["WEBAUTHN_ORIGINS"] = "https://other.net"
        self.assertIn("WEBAUTHN_ORIGINS", fails(run(d)))

    def test_missing_secret_id(self):
        d = good()
        del cfg(d)["PAYOUT_TOKEN_SECRET_ID"]
        r = run(d)
        self.assertIn("secret ids", fails(r))
        self.assertIn("PAYOUT_TOKEN present", fails(r))

    def test_plaintext_with_provider(self):
        self.assertIn("plaintext secrets", fails(run(good(), [{"INTERNAL_TOKEN": "x" * 32}])))

    def test_secret_ids_without_provider(self):
        d = good()
        del cfg(d)["GLASSBOX_SECRETS_PROVIDER"]
        self.assertIn("secret ids", fails(run(d)))

    def test_plaintext_tokens_must_differ(self):
        d = good()
        for k in [k for k in cfg(d) if k.endswith("_SECRET_ID")]:
            del cfg(d)[k]
        del cfg(d)["GLASSBOX_SECRETS_PROVIDER"]
        t = "a" * 40
        r = run(d, [{"INTERNAL_TOKEN": t, "PAYOUT_TOKEN": t, "STAFF_TOKEN": "s" * 40, "DATABASE_URL": "postgres://u@h/db"}])
        self.assertIn("PAYOUT_TOKEN != INTERNAL_TOKEN", fails(r))
        r = run(d, [{"INTERNAL_TOKEN": t, "PAYOUT_TOKEN": "b" * 40, "STAFF_TOKEN": "s" * 40, "DATABASE_URL": "postgres://u@h/db"}])
        self.assertEqual(statuses(r, "PAYOUT_TOKEN != INTERNAL_TOKEN"), [cdc.PASS])

    def test_kms_variables_and_seeds(self):
        d = good()
        del cfg(d)["GLASSBOX_VAULT_KMS_KEY"]
        cfg(d)["GLASSBOX_LOG_KEY"] = "c2VlZA=="
        r = run(d)
        self.assertIn("KMS key variables", fails(r))
        self.assertIn("local key seeds", fails(r))

    def test_donation_mode_demo(self):
        d = good()
        cfg(d)["DONATION_MODE"] = "demo"
        self.assertIn("DONATION_MODE", fails(run(d)))

    def test_optional_features_need_urls(self):
        d = good()
        cfg(d)["VALKEY_ENABLED"] = "1"
        cfg(d)["NATS_ENABLED"] = "1"
        self.assertEqual({"VALKEY_ENABLED", "NATS_ENABLED"} - set(fails(run(d))), set())
        cfg(d)["VALKEY_URL_SECRET_ID"] = SID + "valkey-url-AbCdEf"
        self.assertNotIn("VALKEY_ENABLED", fails(run(d)))


class PayoutRails(unittest.TestCase):
    def mpesa(self, **extra):
        d = good()
        cfg(d).update({"PAYOUT_RAIL": "mpesa", "MPESA_ENV": "production", "MPESA_SHORTCODE": "600000", "MPESA_INITIATOR_NAME": "init",
                       "MPESA_CALLBACK_BASE_URL": "https://gw.charity.org", "MPESA_CERT_PATH": "/etc/cert.pem",
                       "MPESA_CALLBACK_IPS": "196.201.214.0/24", "PAYOUT_ROUTES": "+254:mpesa:KES:safaricom",
                       "PAYOUT_FX_RATES": '{"KES":"129.5"}', "PAYOUT_FX_AS_OF": "2026-12-01", "PAYOUT_LIMITS": "{}",
                       "PAYOUT_DAILY_CAP_USD": "500",
                       **{f"MPESA_{n}_SECRET_ID": SID + n for n in ("CONSUMER_KEY", "CONSUMER_SECRET", "CALLBACK_SECRET", "INITIATOR_PASSWORD")}})
        cfg(d).update(extra)
        return d

    def test_complete_mpesa_has_no_failures(self):
        self.assertEqual(fails(run(self.mpesa())), [])

    def test_mpesa_production_needs_callback_ips(self):
        d = self.mpesa()
        del cfg(d)["MPESA_CALLBACK_IPS"]
        self.assertIn("MPESA_CALLBACK_IPS", fails(run(d)))

    def test_mpesa_env_has_no_default(self):
        d = self.mpesa()
        del cfg(d)["MPESA_ENV"]
        self.assertIn("MPESA_ENV", fails(run(d)))

    def test_routes_fx_limits_required(self):
        d = self.mpesa()
        for k in ("PAYOUT_ROUTES", "PAYOUT_FX_RATES", "PAYOUT_LIMITS"):
            del cfg(d)[k]
        self.assertTrue({"PAYOUT_ROUTES", "PAYOUT_FX_RATES", "PAYOUT_LIMITS"} <= set(fails(run(d))))

    def test_simulated_async_refused(self):
        d = good()
        cfg(d)["PAYOUT_RAIL"] = "simulated-async"
        self.assertIn("PAYOUT_RAIL", fails(run(d)))

    def test_me_rail_mainnet_requires_kms(self):
        d = good()
        cfg(d).update({"PAYOUT_RAIL": "me", "ME_REST_URL": "https://rest.me", "ME_CHAIN_ID": "me-chain", "ME_BECH32_PREFIX": "me", "ME_FEE_DENOM": "umec",
                       "ME_FEE_AMOUNT": "1", "ME_GAS_LIMIT": "200000", "ME_TREASURY_CONTRACT": "me1abc", "ME_AGENT_KMS_KEY": "alias/a", "ME_OPERATOR_KMS_KEY": "alias/o"})
        self.assertEqual(fails(run(d)), [])
        del cfg(d)["GLASSBOX_KEY_PROVIDER"]
        self.assertIn("PAYOUT_RAIL=me mainnet", fails(run(d)))

    def test_me_rail_missing_settings(self):
        d = good()
        cfg(d)["PAYOUT_RAIL"] = "me"
        self.assertIn("PAYOUT_RAIL=me chain settings", fails(run(d)))


class Cluster(unittest.TestCase):
    def test_missing_service_account_name(self):
        d = good()
        del d[1]["spec"]["template"]["spec"]["serviceAccountName"]
        self.assertIn("Deployment serviceAccountName", fails(run(d)))

    def test_dangling_service_account(self):
        d = good()
        d[1]["spec"]["template"]["spec"]["serviceAccountName"] = "nope"
        self.assertIn("ServiceAccount exists", fails(run(d)))

    def test_shared_role(self):
        d = good()
        d[5]["metadata"]["annotations"]["eks.amazonaws.com/role-arn"] = ARN + "api"
        self.assertIn("one role per service", fails(run(d)))

    def test_load_balancer_service(self):
        d = good()
        d[3]["spec"]["type"] = "LoadBalancer"
        self.assertIn("Service exposure", fails(run(d)))

    def test_ingress_internal_path(self):
        d = good()
        ing = [x for x in d if x["kind"] == "Ingress"][0]
        ing["spec"]["rules"][0]["http"]["paths"].append({"path": "/internal", "pathType": "Prefix", "backend": {"service": {"name": "api"}}})
        self.assertIn("Ingress routes", fails(run(d)))

    def test_ingress_catch_all_to_api(self):
        d = good()
        ing = [x for x in d if x["kind"] == "Ingress"][0]
        ing["spec"]["rules"][0]["http"]["paths"][0]["path"] = "/"
        self.assertIn("Ingress routes", fails(run(d)))

    def test_ingress_gateway_only_webhooks(self):
        d = good()
        ing = [x for x in d if x["kind"] == "Ingress"][0]
        ing["spec"]["rules"][0]["http"]["paths"].append({"path": "/v1/tools", "pathType": "Prefix", "backend": {"service": {"name": "gateway"}}})
        self.assertIn("Ingress -> gateway", fails(run(d)))


class Parsing(unittest.TestCase):
    def test_env_file(self):
        self.assertEqual(cdc.parse_env_file("# c\nexport A=1\nB='two words'\n\nC=\"3\"\nbad\n"), {"A": "1", "B": "two words", "C": "3"})

    def test_secret_data_base64_is_read_but_not_printed(self):
        d = good()
        d.append({"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "glassbox-secrets"}, "stringData": {"INTERNAL_TOKEN": "sup3rs3cretvalue-123456"}})
        r = run(d)
        self.assertIn("plaintext secrets", fails(r))
        self.assertNotIn("sup3rs3cretvalue", cdc.render_table(r))

    def test_cli_exit_code(self):
        p = pathlib.Path(__file__).with_name("_tmp_good.yaml")
        try:
            p.write_text(yaml.safe_dump_all(good()))
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(cdc.main([str(p)]), 0)
            bad = good()
            cfg(bad)["GLASSBOX_DEV_KEYS"] = "1"
            p.write_text(yaml.safe_dump_all(bad))
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(cdc.main([str(p)]), 1)
        finally:
            p.unlink(missing_ok=True)


if __name__ == "__main__":
    unittest.main()
