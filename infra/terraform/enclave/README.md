# infra/terraform/enclave

An enclave-enabled parent EC2 instance for the Glassbox inference service (`enclave/`), plus an
optional KMS key whose policy opens only to the measured enclave image.

## Status, plainly

- `terraform fmt -check` and `terraform validate` were run (after `terraform init -backend=false`).
  Validate only checks the configuration against the provider's schema.
- **It has never been planned or applied.** No AWS account, credentials or API were used. Whether it
  creates what is described below, whether AWS accepts the KMS key policy as written, and whether a
  real enclave can then decrypt, are all **unconfirmed**.
- Nothing here installs the Nitro Enclaves CLI or starts an enclave. That is `enclave/README.md`.

## What it creates

| Resource | Notes |
| --- | --- |
| `aws_launch_template.parent` | `enclave_options { enabled = true }` (AWS: `--enclave-options 'Enabled=true'`), IMDSv2 only with hop limit 1, encrypted gp3 root volume, no hibernation (AWS: enclaves and hibernation cannot be combined). |
| `aws_iam_role.parent` + instance profile | `AmazonSSMManagedInstanceCore` for shell access without an inbound port; optionally `kms:Decrypt` on one key. |
| `aws_security_group.parent` | **No inbound rules** unless `proxy_client_security_group_ids` is set (then only TCP `proxy_port` from those groups). Egress: HTTPS only, to `egress_https_cidrs`. |
| `aws_instance.parent` | Only if `create_instance = true`. |
| `aws_kms_key.model` | Only if `create_kms_key = true` and `allowed_pcr0` is set. |
| output `kms_key_policy_json` | The example key policy, whenever `allowed_pcr0` is set, so you can apply it to a key you manage elsewhere. |

### Why no inbound at all

The parent talks to the enclave over vsock, which is not a network interface, and the agents call the
proxy over `127.0.0.1` when they run on the parent. SSH is replaced by SSM Session Manager. Opening
the proxy port to other hosts is an explicit choice (`proxy_client_security_group_ids`), limited to named
security groups and never to a CIDR. The proxy holds no secret and verifies nothing; a compromised
parent cannot forge an attested output (it has no enclave key and cannot reach inside), but it can
refuse service or read the applicant text it forwards (see `docs/attestation.md`, threat model).

## The KMS key policy

`kms.tf` grants `kms:Decrypt` to the parent role only when the request carries an attestation document
whose measurements match: `kms:RecipientAttestation:ImageSha384` and `kms:RecipientAttestation:PCR0`
(both = `allowed_pcr0`), plus `PCR1`, `PCR2` and `PCR8` when given, under the `StringEqualsIgnoreCase`
operator. A request with no attestation document cannot satisfy the condition, so is refused.

Sources, read for this module: <https://docs.aws.amazon.com/enclaves/latest/user/kms.html> (example key
policy; keys `kms:RecipientAttestation:ImageSha384` and `kms:RecipientAttestation:PCR<n>`; operator
`StringEqualsIgnoreCase`; the quoted sentence about requests without a document), and
<https://docs.aws.amazon.com/enclaves/latest/user/cmd-nitro-build-enclave.html> (where PCR0, PCR1, PCR2
and, for signed images, PCR8 come from). AWS's example also grants `GenerateDataKey` and
`GenerateRandom`; this module grants `Decrypt` only.

**Unconfirmed:**

- That KMS accepts this document byte for byte, and applies the condition exactly as described, was not
  tested.
- `kms:DeriveSharedSecret` and attestation: not stated on the page read, so not used.
- The key policy has no "enable IAM policies" statement for the account root on purpose: that statement
  would let any IAM policy grant an unconditioned `Decrypt`. The cost is that the key is administered
  only by `key_admin_arns` (or, if empty, the account root for the listed administration actions, which
  do not include any use of the key). **Whoever holds `kms:PutKeyPolicy` can remove the attestation
  condition, so key administrators are inside the trust boundary of "only the measured enclave".**
- PCR0 pins one exact image. Rebuilding the image changes PCR0, so rotating means updating
  `allowed_pcr0` here and publishing a new model manifest. Pinning `PCR8` (the signing certificate)
  instead lets rebuilds under the same signing key pass without a policy change, at the price of
  trusting that signing key.

## Use

```hcl
module "enclave" {
  source       = "./infra/terraform/enclave"
  vpc_id       = "vpc-..."
  ami_id       = "ami-..."          # Linux with aws-nitro-enclaves-cli installed (see enclave/README.md)
  instance_type = "m6i.xlarge"      # Nitro-based type from AWS's list; m6i.large is excluded
  allowed_pcr0 = "<PCR0 from nitro-cli build-enclave>"
  create_kms_key = true
}
```

```
terraform init -backend=false && terraform validate     # what was run
# terraform plan / apply were NOT run; do that yourself, in your own account, and read the plan.
```
