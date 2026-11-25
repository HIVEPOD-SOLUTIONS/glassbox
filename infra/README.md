# infra

- `terraform/`: cloud resources (VM or container host, managed Postgres, object storage, CDN for log tiles).
- `k8s/`: manifests or a Helm chart for the pilot (2 replicas per service across 2 zones).

Hackathon hosting needs only one small VM running `docker compose` plus a public URL for the
demo. Leave Terraform and k8s for grant phase 1.
