# Deploying LinkVault on one server

`deploy/compose.yaml` runs LinkVault, PostgreSQL and Caddy on a single Linux host. Full-text search runs in PostgreSQL. Caddy gets a Let's Encrypt certificate for the site address on its own. The image is built on the server from this checkout.

Current instance: https://159-148-104-114.sslip.io, an OpenStack VM `linkvault` (flavor `gp-4-2-96`: 2 vCPU, 4 GB RAM, 96 GB disk; Ubuntu 24.04; security group `linkvault` with TCP 22/80/443 and UDP 443). SSH alias `linkvault` (user `ubuntu`). The app lives in `/opt/linkvault`.

## Requirements

- Docker with the Compose plugin and rsync on the server (`apt install docker.io docker-compose-v2 rsync`).
- 4 GB RAM plus 2 GB swap is enough to build the image and run it; preserving a page briefly takes 2 to 3 GB.
- A DNS name pointing at the server. Without one, `<ip-with-dashes>.sslip.io` resolves to the IP.
- Ports 80 and 443 open.

## First deploy

1. Copy the checkout to the server. Anchor the excludes so nested folders with the same names (such as `apps/web/e2e/data`) are kept:

   ```bash
   rsync -az --delete \
     --exclude /.git --exclude /.env --exclude /data --exclude /pgdata \
     --exclude node_modules --exclude .next --exclude /apps/web/public --exclude /apps/ui/dist \
     ./ linkvault:/opt/linkvault/
   ```

2. Create `/opt/linkvault/.env` (mode 600) on the server:

   ```bash
   SITE_ADDRESS=159-148-104-114.sslip.io
   NEXTAUTH_URL=https://159-148-104-114.sslip.io/api/v1/auth
   NEXTAUTH_SECRET=<openssl rand -hex 32>
   POSTGRES_PASSWORD=<openssl rand -hex 24>
   NEXT_PUBLIC_ADMIN=1
   ```

   `NEXT_PUBLIC_ADMIN=1` makes the first user (id 1) the administrator. Other settings are listed in `.env.sample`.

3. Build and start:

   ```bash
   ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml up -d --build'
   ```

   The first build takes about 15 minutes on 2 vCPUs. Database migrations run when the app container starts.

4. Open the site, register the administrator account, then close registration by adding `NEXT_PUBLIC_DISABLE_REGISTRATION=true` to `.env` and recreating the app container:

   ```bash
   ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml up -d linkvault'
   ```

   The administrator can still add users under Admin.

## Redeploy

Run the rsync from step 1, then:

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml up -d --build && docker image prune -f'
```

### Upgrading from a version with Meilisearch

Search used to run in a separate Meilisearch container. Before the rsync, stop and remove it with the old compose file, and delete its data, which nothing reads anymore:

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml rm -sf meilisearch && sudo rm -rf meili_data'
```

Then redeploy as above and delete the `MEILI_MASTER_KEY` line from `.env`. On its first start the worker indexes every link again in the background; until it's done, search finds only the links already indexed (Admin, Background jobs shows the progress).

### Upgrading from a version with Next.js

The image now runs the Go server and the worker only; the Go server also serves the web UI. `.env` stays as it is: the `NEXTAUTH_*` and `NEXT_PUBLIC_*` names are kept, and sign-ins and API keys stay valid. Redeploy as above; afterwards the old build folders on the server can be deleted:

```bash
ssh linkvault 'cd /opt/linkvault && rm -rf apps/web/.next apps/web/public'
```

## Operations

- Logs: `docker compose --env-file .env -f deploy/compose.yaml logs -f linkvault`
- Data lives next to the checkout on the server: `data/` (preserved files) and `pgdata/` (PostgreSQL, including the search index). Caddy's certificates are in the `linkvault_caddy_data` volume.
- Database backup: `docker compose --env-file .env -f deploy/compose.yaml exec -T postgres pg_dump -U postgres postgres | gzip > linkvault-$(date +%F).sql.gz`
- Every container restarts on failure and after a reboot (`restart: unless-stopped`).

## Teardown

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml down'
```

Add `-v` and delete `data/` and `pgdata/` to remove all data. Delete the VM and the `linkvault` security group in OpenStack to remove the server.
