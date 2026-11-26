# infra

- `k8s/`: kustomize manifests for the log, API, gateway, anchor and web (`kubectl kustomize infra/k8s`).
  Renders cleanly but has not been applied to a real cluster. Postgres is external. Secrets are a template
  (`secrets.example.yaml`): the key list is in the file. The images (`ghcr.io/glassbox/*`) are placeholders until a
  registry is chosen. The web image needs `NEXT_PUBLIC_API_URL` / `NEXT_PUBLIC_LOG_URL` / `NEXT_PUBLIC_ANCHOR_URL` at build time; the anchor service must be reachable from visitors' browsers.
- `terraform/`: not written. Hackathon hosting needs one small VM running `docker compose` and a public URL; add
  Terraform when there is a cloud account and a pilot to host.

Gaps before real money: run the API as a non-superuser Postgres role (so row-level security applies), replace the
shared staff token with passkeys, move keys into a KMS or HSM, serve the log's tiles from object storage/CDN, and add
mTLS between services.
