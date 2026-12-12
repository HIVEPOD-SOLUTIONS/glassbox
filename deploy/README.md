# One-VM demo deployment

Docker Compose on a single VM, with Caddy for HTTPS and an external Postgres (such as Aiven). Demo only: it runs on public dev keys
with simulated payouts, so nothing here should hold real money or real recipients.

1. VM: Linux, 2 vCPU / 4 GB or more, Docker with the compose plugin, ports 80 and 443 open to the internet.
2. Postgres: an empty database. Aiven: if you use its IP allow-list, add the VM's public IP.
3. DNS: point `<domain>`, `api.<domain>`, `log.<domain>` and `anchor.<domain>` at the VM, or use `<ip>.sslip.io` as the domain.
4. `cp vm.env.example .env.vm` and fill it in (DOMAIN, DATABASE_URL, the random INTERNAL_TOKEN, CORS_ORIGIN).
5. `docker compose -f docker-compose.vm.yml --env-file .env.vm up -d --build`
6. Check `https://api.<domain>/healthz`, then open `https://<domain>`. Staff sign in with passkeys: see "Staff accounts" below.

The web image bakes `DOMAIN` in at build time: after changing it, rebuild with `up -d --build web`.
To reset the data: `docker compose -f docker-compose.vm.yml down -v`, then empty the database
(`DROP SCHEMA public CASCADE; CREATE SCHEMA public;`).

## CI/CD (GitHub Actions)

`.github/workflows/deploy.yml` runs after the `ci` workflow passes on `main` (or by hand from the Actions tab): it builds the
log, api, gateway, anchor and web images, pushes them to Docker Hub as `<user>/glassbox-<service>:<commit sha>` (and `latest`),
copies `docker-compose.cd.yml` and `Caddyfile` to `~/glassbox` on the VM, pulls, restarts and health-checks.

GitHub: Settings > Secrets and variables > Actions.

| Where | Name | Value |
|---|---|---|
| Secret | `DOCKER_USERNAME` | Docker Hub username |
| Secret | `DOCKER_PASSWORD` | Docker Hub access token (Account settings > Personal access tokens, read/write) |
| Secret | `SSH_HOST` | the VM's public IP or hostname |
| Secret | `SSH_USERNAME` | the VM login user |
| Secret | `SSH_PRIVATE_KEY` | private key (whole file) whose public half is in that user's `~/.ssh/authorized_keys` |
| Variable | `DOMAIN` | the same value as `DOMAIN` in `.env.vm`; baked into the web image |

On the VM, once: `mkdir -p ~/glassbox`, then put the filled-in `.env.vm` at `~/glassbox/.env.vm` (it holds `DATABASE_URL` and the
tokens, so they never go to GitHub). The VM needs Docker with the compose plugin and ports 80 and 443 open.
Roll back: re-run with an older sha, or on the VM `TAG=<old sha> IMAGE_PREFIX=<user> docker compose -f docker-compose.cd.yml --env-file .env.vm up -d`.

## Staff accounts (multi-user)

`vm.env.example` sets `STAFF_AUTH=passkey` and has no `STAFF_TOKEN`: every person signs in with their own passkey (`docs/passkeys.md`).
`INTERNAL_TOKEN` stays: it is the services' own secret for calling each other, not a staff login.

**Real charity, no demo data.** `cmd/charity-init` creates your charity and its first administrator and prints that person's
passkey link. It needs no shared staff token and no development keys, so it replaces steps 1 to 4 below (they are for the demo seed):

```
cd services/api
DATABASE_URL='<aiven url>' go run ./cmd/charity-init -charity-id charity_main -name "Your Charity" \
  -root-did did:key:z6Mk... -admin-name "Ada Obi" -base-url https://<domain>
```

`-charity-id` must equal `CHARITY_ID` in `.env.vm`; `-root-did` is the charity's public did:key. Open the link on the admin's device, create a
passkey and sign in at `/charity`. From then on add people in the portal (**Passkeys**, **Add a person**, which makes their link too), and
enrol a second admin. Rules and agent permissions are then published and granted from the same page. The steps below remain for the
demo seed and for adding a person by hand.

A fresh database has no staff and (before this) no screen for adding them, so bootstrap once. The seed command only works with the shared
token, so the token exists on the VM for these few minutes and then goes away:

1. On the VM, add to `.env.vm`: `STAFF_AUTH=both` and `STAFF_TOKEN=<a throwaway: openssl rand -hex 32>` (replace the `STAFF_AUTH=passkey`
   line), then `docker compose -f docker-compose.cd.yml --env-file .env.vm up -d --force-recreate api`
   (with `IMAGE_PREFIX` and `TAG` exported, or use the `docker-compose.vm.yml` file if you build on the VM).
2. Seed the demo charity (staff `stf_lead`, `stf_admin`, `stf_reviewer`, the signed rule, delegations), from your own machine:

   ```
   cd services/api
   DATABASE_URL='<aiven url>' API_URL=https://api.<domain> LOG_URL=https://log.<domain> \
     INTERNAL_TOKEN=<same as .env.vm> STAFF_TOKEN=<the throwaway> GLASSBOX_DEV_KEYS=1 SPECS_DIR=../../specs go run ./cmd/seed
   ```

3. Remove `STAFF_TOKEN` from `.env.vm`, set `STAFF_AUTH=passkey` again and recreate `api` as in step 1. The shared token no longer exists.
4. Create the first admin's enrollment link straight in the database (no sign-in needed):

   ```
   cd services/api
   DATABASE_URL='<aiven url>' CHARITY_ID=charity_demo go run ./cmd/staff-enroll -staff stf_admin -ttl 1h -base-url https://<domain>
   ```

   Open the link on the admin's device, create a passkey, then sign in at `https://<domain>/charity` with **Use a passkey**.
5. Add each real person as a row (roles used by the seed: `admin`, `program_lead`, `reviewer`), then, signed in as admin, open **Passkeys**
   and press **Create link** for them; send each link privately:

   ```
   psql "$DATABASE_URL" -c "SELECT set_config('app.charity_id','charity_demo',false)" \
     -c "INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_ada','charity_demo','Ada Obi','reviewer')"
   ```

   If row-level security rejects the insert, run both statements in one transaction.
6. Enrol at least two admins, so losing one authenticator doesn't lock you out.
