# NATS JetStream events (optional)

Glassbox can publish notifications to NATS JetStream so other systems can watch what happens: a record
appended to the log, a payout finished, a delegation revoked, a call blocked. It is **off by default** and
nothing needs it: with it off, every service behaves as it did before it existed.

## Turning it on and off

| Variable | Default | Meaning |
|---|---|---|
| `NATS_ENABLED` | `0` | `1` turns it on, `0` turns it off. Anything else stops the service at start, so a typo cannot leave it in the wrong state. |
| `NATS_URL` | none | `nats://[user:password@]host:4222`, or `tls://host:4222`. Required when enabled; ignored when disabled. |
| `NATS_URL_SECRET_ID` | none | With Secrets Manager (`GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager`), the secret holding the URL. A plaintext `NATS_URL` is then refused. |
| `NATS_CREDS_FILE` | none | Path to a `.creds` file (JWT and NKey seed), for Synadia Cloud or a server in operator mode. Mount it from a Kubernetes secret. |
| `NATS_CA_FILE` | none | PEM of the CA that signed the server, when it is not in the system roots. |
| `NATS_OFF_FILE` | none | While this file exists nothing is published, **without a restart**. `touch` it to switch off, delete it to switch back on (checked every second). |
| `NATS_STREAM` | `GLASSBOX` | The JetStream stream that stores the events. |
| `NATS_STREAM_REPLICAS` | `1` | Copies of the stream when Glassbox has to create it (1 to 5; needs that many servers). |
| `NATS_QUEUE_SIZE` | `1000` | Events held in memory while they are being sent (10 to 100000). |
| `NATS_TIMEOUT_MS` | `2000` | The longest one connect or publish may take (100 to 30000). |

The API, the gateway and the log service each read these. Each logs its state at start (`nats events: on`,
`connecting` or `disabled`).

If the stream does not exist, the first service to connect creates it: file storage, events kept for 7 days,
oldest discarded first, duplicates (same event id) within two minutes dropped. If a stream over
`glassbox.>` already exists under any name, for example one an operator made with their own limits, it is used
as it is.

## The events

Every event is JSON: `{"id", "type", "time", "service", "data"}`. `id` is unique and is also the stream's
duplicate-detection id. The subject is `glassbox.` plus the type.

| Subject | From | Data |
|---|---|---|
| `glassbox.log.<record type>`, for example `glassbox.log.gateway.block` | log | `index`, `type`, `subject`, `leaf_hash`, `signer` of a record that was just appended (not for a duplicate). The record's content stays in the log. |
| `glassbox.payout.sent`, `glassbox.payout.failed` | api | `payout_id`, `status`, `amount_cents`. Only when this call changed the payout. |
| `glassbox.alert.delegation_revoked` | api | `delegation_id`, `revoked_by`, `log_index`. |
| `glassbox.alert.gateway_block` | gateway | `delegation_id`, `tool`, `failed_check`, `log_index` of a call the gateway refused. |

An event holds ids, statuses and counts only. Never a token or its hash, a recipient, a phone number, a
name, or the text of a failure reason (which can come from a provider).

Watch them with the tail command: `NATS_URL=nats://localhost:4222 go run ./lib/events/cmd/eventtail -all` (from
`lib/`; add `-subject 'glassbox.alert.>'` to filter). It reads with `NATS_CREDS_FILE` and `NATS_CA_FILE` too.

## What it never does

These are notifications, not inputs. **No service reads an event to decide anything**, so one that is late,
dropped or never sent cannot change what is paid. The transparency log and Postgres remain the record.

- Publishing **never blocks and never fails** the request. Events go on a bounded in-memory queue and a
  worker sends them. Off, down, slow, wrong credentials or a full queue all mean the event is **dropped and
  counted**, and the service carries on exactly as it would without NATS.
- Delivery is **best effort from the service to NATS**, then durable in the stream. An event queued while the
  server is down, or in a service that crashes before sending it, is lost. Anything that must not be missed
  should read the log (`/v1/entries`), which is the source of truth, and use the events as a hint to look.
- After three failures in a row the publisher stops dialling for five seconds, so a dead server does not
  slow the service.
- Events are published after the database commit, so a rolled-back change is never announced.

## Running it

**Locally**: `docker compose up nats` (it starts `nats:2 -js`), then `NATS_ENABLED=1` and
`NATS_URL=nats://localhost:4222`.

**Synadia Cloud** (hosted): create a team and an account, make a user, download its `.creds` file, and use the
`tls://connect.ngs.global` URL with `NATS_CREDS_FILE`. Mount the file from a Kubernetes secret.

**Your own cluster**: the official NATS Helm chart with JetStream on. Keep it inside the VPC; the network
policies already allow port 4222 to the VPC from the API, gateway and log. For a server outside the VPC, add its
port to the HTTPS egress rules instead.

**Terraform** (`infra/terraform/aws`): `nats_enabled = true` creates the `nats-url` secret shell and lets the
API, gateway and log read it. AWS has no managed NATS, so it creates no server. Put the URL in the secret
(`aws secretsmanager put-secret-value`), then set `NATS_ENABLED: "1"` in `infra/k8s/config.yaml`
(`NATS_URL_SECRET_ID` is in the `service_env` output).

## Checking it

```bash
docker run --rm -p 4222:4222 nats:2 -js
NATS_TEST_URL=nats://localhost:4222 go test ./lib/events -v      # from lib/
```

The unit tests use an in-memory publisher. `NATS_TEST_URL` also runs the publisher against a real server, and
adding `NATS_TEST_CONTAINER=<docker container name>` also stops and starts that container under a running
publisher.
