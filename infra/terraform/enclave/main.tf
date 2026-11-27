# The parent instance for a Nitro enclave: a launch template with enclave_options enabled, an instance
# profile, and a security group. See README.md for what this does and does not establish.

locals {
  partition = data.aws_partition.current.partition
  kms_arn   = var.create_kms_key ? aws_kms_key.model[0].arn : var.kms_key_arn
}

# ---- network ----

resource "aws_security_group" "parent" {
  name_prefix = "${var.name_prefix}-parent-"
  description = "Parent instance of the Glassbox Nitro enclave. No inbound unless a client group is listed."
  vpc_id      = var.vpc_id
  tags        = merge(var.tags, { Name = "${var.name_prefix}-parent" })

  lifecycle {
    create_before_destroy = true
  }
}

# The only inbound rule, and only for the groups the caller names: the proxy port. Nothing else: no SSH
# (use SSM Session Manager through the instance profile), no ICMP, no 443.
resource "aws_vpc_security_group_ingress_rule" "proxy_clients" {
  for_each = toset(var.proxy_client_security_group_ids)

  security_group_id            = aws_security_group.parent.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = var.proxy_port
  to_port                      = var.proxy_port
  description                  = "Inference proxy, from a named client security group"
}

resource "aws_vpc_security_group_egress_rule" "https" {
  for_each = toset(var.egress_https_cidrs)

  security_group_id = aws_security_group.parent.id
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  description       = "HTTPS: package mirrors, ECR, SSM, the Glassbox API"
}

# ---- identity ----

data "aws_iam_policy_document" "assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "parent" {
  name_prefix        = "${var.name_prefix}-parent-"
  assume_role_policy = data.aws_iam_policy_document.assume.json
  tags               = var.tags
}

# Shell access without an inbound port (Session Manager).
resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.parent.name
  policy_arn = "arn:${local.partition}:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

# The enclave asks KMS to decrypt with the parent's credentials (the enclave has no network: the parent's
# kms-proxy forwards the request). This is only the identity-side permission; whether KMS answers is the KEY
# policy's call, and see kms.tf for one that answers only to the measured enclave.
data "aws_iam_policy_document" "kms_decrypt" {
  count = local.kms_arn == null ? 0 : 1

  statement {
    sid       = "AskKmsToDecrypt"
    actions   = ["kms:Decrypt"]
    resources = [local.kms_arn]
  }
}

resource "aws_iam_role_policy" "kms_decrypt" {
  count  = local.kms_arn == null ? 0 : 1
  name   = "kms-decrypt"
  role   = aws_iam_role.parent.id
  policy = data.aws_iam_policy_document.kms_decrypt[0].json
}

resource "aws_iam_instance_profile" "parent" {
  name_prefix = "${var.name_prefix}-parent-"
  role        = aws_iam_role.parent.name
  tags        = var.tags
}

# ---- the instance ----

resource "aws_launch_template" "parent" {
  name_prefix   = "${var.name_prefix}-parent-"
  image_id      = var.ami_id
  instance_type = var.instance_type
  ebs_optimized = true
  user_data     = var.user_data_base64
  tags          = var.tags

  # The switch that makes this a Nitro-enclave-capable instance. AWS: you cannot enable hibernation
  # and enclaves on the same instance, so hibernation_options is deliberately absent.
  enclave_options {
    enabled = true
  }

  iam_instance_profile {
    arn = aws_iam_instance_profile.parent.arn
  }

  vpc_security_group_ids = [aws_security_group.parent.id]

  # IMDSv2 only, one hop: a process in a container on the parent cannot reach the instance credentials.
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  block_device_mappings {
    device_name = "/dev/xvda"
    ebs {
      volume_size           = var.root_volume_gb
      volume_type           = "gp3"
      encrypted             = true
      delete_on_termination = true
    }
  }

  tag_specifications {
    resource_type = "instance"
    tags          = merge(var.tags, { Name = "${var.name_prefix}-parent" })
  }
}

resource "aws_instance" "parent" {
  count     = var.create_instance ? 1 : 0
  subnet_id = var.subnet_id

  launch_template {
    id      = aws_launch_template.parent.id
    version = aws_launch_template.parent.latest_version
  }

  lifecycle {
    precondition {
      condition     = var.subnet_id != null
      error_message = "create_instance needs subnet_id."
    }
  }
}
