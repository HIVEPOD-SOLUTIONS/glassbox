import sys
import types

import pytest

from glassbox_provenance import kms, secretstore
from glassbox_provenance.awsregion import aws_region


def test_the_region_comes_from_aws_region_first_then_aws_default_region():
    assert aws_region({"AWS_REGION": "us-east-1", "AWS_DEFAULT_REGION": "eu-west-1"}) == "us-east-1"
    assert aws_region({"AWS_DEFAULT_REGION": "eu-west-1"}) == "eu-west-1"
    assert aws_region({"AWS_REGION": "  ", "AWS_DEFAULT_REGION": "eu-west-1"}) == "eu-west-1"
    assert aws_region({}) is None


def fake_boto3(monkeypatch, refuse_without_region: bool):
    """A boto3 stand-in that behaves like the real one about regions: it reads only AWS_DEFAULT_REGION, and refuses a client with none."""
    made = {}

    class Meta:
        def __init__(self, region):
            self.region_name = region

    class Client:
        def __init__(self, region):
            self.meta = Meta(region)

    def client(name, region_name=None, config=None):
        region = region_name  # the real boto3 would also look at AWS_DEFAULT_REGION and its config files; this fake does not
        if refuse_without_region and not region:
            raise RuntimeError("You must specify a region.")
        made[name] = region
        return Client(region)

    boto3 = types.ModuleType("boto3")
    boto3.client = client
    botocore = types.ModuleType("botocore")
    config = types.ModuleType("botocore.config")
    config.Config = lambda **kw: object()
    monkeypatch.setitem(sys.modules, "boto3", boto3)
    monkeypatch.setitem(sys.modules, "botocore", botocore)
    monkeypatch.setitem(sys.modules, "botocore.config", config)
    return made


def test_a_server_that_sets_only_aws_region_gets_working_kms_and_secrets_clients(monkeypatch):
    made = fake_boto3(monkeypatch, refuse_without_region=True)
    monkeypatch.setenv("AWS_REGION", "us-east-1")
    monkeypatch.delenv("AWS_DEFAULT_REGION", raising=False)
    kms.Boto3KmsClient()
    secretstore.Boto3SecretsClient()
    assert made == {"kms": "us-east-1", "secretsmanager": "us-east-1"}


def test_with_no_region_at_all_the_error_says_what_to_set(monkeypatch):
    fake_boto3(monkeypatch, refuse_without_region=True)
    monkeypatch.delenv("AWS_REGION", raising=False)
    monkeypatch.delenv("AWS_DEFAULT_REGION", raising=False)
    with pytest.raises(kms.KmsError, match="AWS_REGION"):
        kms.Boto3KmsClient()
    with pytest.raises(secretstore.SecretsError, match="AWS_REGION"):
        secretstore.Boto3SecretsClient()
