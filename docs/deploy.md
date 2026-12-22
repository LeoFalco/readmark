# Deploying hub

Production is one GCP e2-micro running Docker Compose (`hub` + Caddy for TLS) with Postgres on
Supabase. GitHub Actions tests every push to `main`, pushes the image to GHCR and deploys over SSH.

Files: `deploy/compose.yaml`, `deploy/Caddyfile`, `deploy/env.example`, `deploy/vm-setup.sh`,
`deploy/supabase-init.sql`,
`.github/workflows/deploy.yml`. Local development uses `compose.dev.yaml` (see the end).

## 1. Create the VM

In the GCP console (or with `gcloud`), create the instance in a free-tier region:

```sh
gcloud compute instances create hub \
  --zone=us-central1-a --machine-type=e2-micro \
  --image-family=debian-12 --image-project=debian-cloud \
  --boot-disk-size=30GB --boot-disk-type=pd-standard \
  --tags=http-server,https-server
```

Reserve the external IP so DNS does not break on restart:

```sh
gcloud compute addresses create hub-ip --region=us-central1 \
  --addresses="$(gcloud compute instances describe hub --zone=us-central1-a \
    --format='value(networkInterfaces[0].accessConfigs[0].natIP)')"
```

Firewall: the `http-server`/`https-server` tags open 80 and 443 with the default VPC rules
(`default-allow-http`, `default-allow-https`); SSH (22) is open by `default-allow-ssh`. Add UDP
443 if you want HTTP/3:

```sh
gcloud compute firewall-rules create allow-https-udp --allow=udp:443 --target-tags=https-server
```

## 2. Prepare the VM

Create an SSH key pair used only by the deploy workflow (on your machine):

```sh
ssh-keygen -t ed25519 -N "" -C hub-deploy -f hub-deploy
```

Copy the setup script and the public key, then run it (idempotent, safe to repeat):

```sh
gcloud compute scp deploy/vm-setup.sh hub-deploy.pub hub:~ --zone=us-central1-a
gcloud compute ssh hub --zone=us-central1-a -- sudo bash vm-setup.sh hub-deploy.pub
```

It adds a 1 GB swapfile, installs Docker Engine and the compose plugin from Docker's apt
repository, creates the `deploy` user (docker group, `~/hub`, the authorized key), enables
unattended-upgrades and turns on ufw allowing 22, 80 and 443.

## 3. Database on Supabase

1. Create a Supabase project (Free plan) in the AWS region closest to `us-central1`, for example
   `us-east-2` (Ohio). The database password asked there belongs to the `postgres` role; keep it,
   but the app never uses it. The hub uses the project's default database, `postgres`.
2. In the SQL editor, run `deploy/supabase-init.sql` after replacing `CHANGE_ME` with a strong
   password. It creates the login role `hub_app` (not a superuser, no BYPASSRLS) and the schema
   `hub`, and makes `hub` the role's `search_path`.

   Supabase's own `postgres` and `service_role` roles have BYPASSRLS: never use them for the app;
   the service refuses to start with such a role. The schema is `hub` and not `public` because
   the Data API serves `public` to the `anon` and `authenticated` roles, and whatsmeow's device
   store tables have no row level security. The hub does not use the Data API: turn it off in
   Project Settings, Data API.

   The app runs its migrations at startup, so `hub_app` creates and owns the tables. That is
   intended: every tenant table uses `FORCE ROW LEVEL SECURITY`, which applies the policies to the
   owner too.
3. `HUB_DATABASE_URL` is the **session pooler** connection string (Connect, Session pooler) with
   the user changed to `hub_app.<project ref>` and `hub_app`'s password:

   ```text
   postgres://hub_app.<project ref>:<password>@<pooler host>:5432/postgres?sslmode=require
   ```

   Copy the pooler host from the Connect dialog (it looks like
   `aws-1-us-east-2.pooler.supabase.com`); do not build it by hand.

   - Not the direct connection (`db.<project ref>.supabase.co`): it is IPv6 only and the VM and
     Docker's network are IPv4.
   - Not the transaction pooler (port 6543): it does not keep prepared statements, which pgx
     uses.
   - Do not add `pool_max_conns` or other pool parameters to the URL: the device store opens the
     same URL with `database/sql`, which would send them to the server as settings.

   The free plan allows 15 pooled connections per role in session mode. The hub uses at most 9:
   4 in its own pool (pgxpool's default up to 4 CPUs; the e2-micro has 2) plus 5 for the device store (`sessions.DeviceStoreMaxConns`).
   `HUB_DEVICE_DATABASE_URL` is optional; leave it unset to use the same connection.
4. After the first deploy, check in the SQL editor that the tables landed in `hub` and that row
   level security is on:

   ```sql
   SELECT schemaname, count(*) FROM pg_tables WHERE schemaname IN ('hub', 'public') GROUP BY 1;
   -- expected: only hub
   SELECT relname, relrowsecurity, relforcerowsecurity FROM pg_class
   WHERE relnamespace = 'hub'::regnamespace AND relname IN
     ('chats', 'messages', 'contacts', 'users', 'polls', 'poll_votes');
   -- expected: t | t on every row
   ```

Limits of the free plan to keep in mind:

- 500 MB database quota (`HUB_RETENTION` bounds the messages). Staying above it can bring a fair
  use restriction; the database turns read-only only when the 2 GB disk is about 95% full.
- No backups: use `pg_dump` (or `supabase db dump`) if the data matters.
- A project without enough database activity for 7 days is paused. Supabase does not say whether
  pooled connections count, so watch for the warning email; a paused project is restored in the
  dashboard and `/healthz` recovers.

## 4. OAuth apps

Pick the public base URL first (`HUB_BASE_URL`, for example `https://hub.example.com`).

- GitHub: Settings, Developer settings, OAuth Apps, New. Homepage `${HUB_BASE_URL}`, callback
  `${HUB_BASE_URL}/auth/callback/github`.
- Google: Cloud console, APIs and Services, Credentials, OAuth client ID (Web application).
  Authorized redirect URI `${HUB_BASE_URL}/auth/callback/google`. Configure the consent screen
  with the `openid` and `email` scopes.

## 5. Domain

Point an A record for the host (for example `hub.example.com`) at the reserved IP. Without a
domain, use sslip.io: for IP `203.0.113.10` the host is `203-0-113-10.sslip.io`, which resolves to
that IP and gets a normal Let's Encrypt certificate. Use the same host in `HUB_DOMAIN`,
`HUB_BASE_URL` and the OAuth callbacks.

## 6. Configuration on the VM

```sh
gcloud compute ssh hub --zone=us-central1-a
sudo -iu deploy
cd ~/hub
nano .env        # paste deploy/env.example and fill it in
chmod 600 .env
```

Copy `deploy/env.example` from the repository to `~/hub/.env` on the VM (pasting it as above, or
`gcloud compute scp deploy/env.example hub:~` and then `sudo install -m 600 -o deploy -g deploy
~/env.example ~deploy/hub/.env`). It lists every variable with its default. The file in the
repository has no leading dot because `.gitignore` ignores `.env*`; the copy on the VM must be
named `.env`, which `compose.yaml` reads.

Generate `HUB_SESSION_KEY` with `openssl rand -hex 32`. Never set `HUB_ALLOW_RLS_BYPASS` here.

The hub container's healthcheck calls `/livez` (no database access); `/healthz` also pings the
database and is what the deploy workflow checks. `stop_grace_period: 30s` leaves room for the
app's graceful shutdown.

## 7. GitHub configuration

Repository settings, Environments, create `production`, then add:

| Kind | Name | Value |
| --- | --- | --- |
| secret | `DEPLOY_HOST` | reserved IP (or the host name) |
| secret | `DEPLOY_USER` | `deploy` |
| secret | `DEPLOY_SSH_KEY` | contents of the private key `hub-deploy` |
| secret | `DEPLOY_KNOWN_HOSTS` | output of `ssh-keyscan -t ed25519 <DEPLOY_HOST>` (check the fingerprint against the VM: `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`) |
| variable | `HUB_DOMAIN` | the host from step 5 |

The workflow pushes to GHCR with the job's `GITHUB_TOKEN` and logs the VM in with that same token
only for the pull, so nothing else is needed for automatic deploys.

GHCR visibility: after the first push, the package `ghcr.io/leofalco/hub` is private. Either make
it public (Package settings, Change visibility; the image holds no secrets), which lets you pull
by hand on the VM for rollbacks, or keep it private and log in on the VM before manual pulls with a
classic personal access token that has only `read:packages`:

```sh
echo <token> | docker login ghcr.io -u <github user> --password-stdin
```

## 8. First deploy

Push to `main` or run the `deploy` workflow by hand (Actions, deploy, Run workflow). It runs the
tests, builds `linux/amd64`, pushes `ghcr.io/leofalco/hub:<sha>` and `:latest`, copies
`compose.yaml` and `Caddyfile` to `~/hub`, runs `docker compose pull && docker compose up -d` with
`HUB_IMAGE_TAG=<sha>`, and fails unless `https://$HUB_DOMAIN/healthz` answers 200 within about
five minutes. Caddy gets the certificate on the first request; ports 80 and 443 must be reachable.

On the VM:

```sh
cd ~/hub
docker compose ps
docker compose logs -f hub
```

## 9. Rollback

Every image is tagged with its commit sha. To go back:

```sh
cd ~/hub
HUB_IMAGE_TAG=<previous sha> docker compose pull hub
HUB_IMAGE_TAG=<previous sha> docker compose up -d hub
```

To keep the old version across manual `docker compose up` runs, put `HUB_IMAGE_TAG=<sha>` in
`.env` (the workflow's own tag still wins on the next deploy). Alternatively, re-run an earlier
successful `deploy` run from the Actions tab, or revert the commit on `main`. Migrations only move
forward: rolling back past a migration needs a compatible schema.

## Local development

```sh
docker compose -f compose.dev.yaml up -d --build
curl http://localhost:8080/livez
curl http://localhost:8080/healthz
docker compose -f compose.dev.yaml down -v
```

To iterate on the Go code, run only Postgres in Docker and the hub from source:

```sh
scripts/dev.sh
```

It serves `http://localhost:8080`. To sign in locally, put `HUB_GITHUB_CLIENT_ID` and
`HUB_GITHUB_CLIENT_SECRET` (or the Google pair) in `.env.dev`, which git ignores, and add
`http://localhost:8080/auth/callback/github` to that OAuth app's callback URLs.

`deploy/dev-init.sql` creates the login role `hub_app` (not a superuser, no BYPASSRLS) and the
database `hub` owned by it, so row level security applies locally exactly as in production.
