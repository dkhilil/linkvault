# Deploying LinkVault on one server

`deploy/compose.yaml` runs LinkVault and PostgreSQL on a single Linux host and publishes the site in one of two ways, chosen by `COMPOSE_PROFILES` in `.env`: `caddy` serves it on ports 80 and 443 with a Let's Encrypt certificate it gets on its own; `tunnel` serves it through a Cloudflare Tunnel, with no open ports. Full-text search runs in PostgreSQL. The image is built on the server from this checkout.

Current instance: https://linkvault.mitrija.dev, private: it runs on a Raspberry Pi 4 (8 GB, DietPi on Debian 12, arm64) on a home network and is reachable only from that network and through its WireGuard VPN (see Private instance below). SSH alias `linkvault` (user `root`). The app lives in `/opt/linkvault`, its data on the SD card. It is backed up every night at 03:30 UTC to the Oracle Cloud VM 203.0.113.10, and at 02:45 local time to the USB drive (`/media/crucial/linkvault-restic`; see Server backup). Until 2026-12-11 it ran on an OpenStack VM behind a Cloudflare Tunnel; that VM is stopped.

## Requirements

- Docker with the Compose plugin and rsync on the server (`apt install docker.io docker-compose-v2 rsync`). The images need BuildKit: with Docker's own packages (`docker-ce`), also install `docker-buildx-plugin`, or Compose falls back to the old builder and the build stops at `--mount`. Building on a Raspberry Pi 4 takes about 25 minutes, most of it compiling monolith.
- 4 GB RAM plus 2 GB swap is enough to build the image and run it. Running, the server takes about 15 MB; Chromium starts when there are links to preserve and stops a minute after the last one, and a long page (a full Wikipedia article, with screenshot, PDF and single-file copy) peaks at about 0.7 GB.
- With Caddy: a DNS name for the server and, for Let's Encrypt, either ports 80 and 443 open to the Internet (without a DNS name, `<ip-with-dashes>.sslip.io` resolves to the IP) or the domain's DNS on Cloudflare (`CADDY_ACME=cloudflare`, no open ports). With a tunnel: a domain on Cloudflare, and no open ports.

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
   COMPOSE_PROFILES=caddy
   SITE_ADDRESS=linkvault.example.com
   NEXTAUTH_URL=https://linkvault.example.com/api/v1/auth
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

### Private instance: home network and VPN

The site isn't on the Internet at all: Caddy serves it on the server's home network address, gets its certificate through a DNS record instead of a request from Let's Encrypt, and the people allowed in reach it through a VPN.

1. In Cloudflare, create an API token (My Profile > API Tokens) with Zone:Read and DNS:Edit on the domain's zone only.
2. In `.env`: `COMPOSE_PROFILES=caddy` (plus `backup`), `SITE_ADDRESS=linkvault.example.com`, `CADDY_ACME=cloudflare`, `CLOUDFLARE_API_TOKEN=<the token>`, `NEXTAUTH_URL=https://linkvault.example.com/api/v1/auth`. Caddy proves the domain with a `_acme-challenge` TXT record it adds and removes itself.
3. The name resolves only at home: a local DNS record (here Pi-hole, `dns.hosts = ["192.168.1.50 linkvault.example.com"]`), and no public record. Pi-hole's Unbound drops private addresses from public answers anyway, so a public A record to 192.168.1.50 wouldn't help.
4. The VPN: WireGuard on the server (`/etc/wireguard/wg0.conf`, subnet 10.8.0.0/24, UDP 51820 forwarded by the router), with the endpoint `vpn.example.com` kept at the home's public address by a cron job through the same kind of token. Client profiles send only the server's address (`AllowedIPs = 192.168.1.50/32, 10.8.0.1/32`) through the tunnel and use the Pi-hole as DNS, so the name resolves and nothing else changes on the device.

The mobile app and the browser extension use the same address; on a phone, keep the VPN on (WireGuard's on-demand rules can do it outside the home Wi-Fi).

### Other sites on the same Caddy

Caddy holds ports 80 and 443, so other web apps on the server can be published through it with their own names and certificates instead of `http://server:port`. Put their site blocks in `*.caddy` files in a folder outside the checkout (the rsync with `--delete` would remove them from it) and name the folder in `.env`: `CADDY_SITES_DIR=/etc/linkvault-caddy/sites`. Without it, Caddy reads `deploy/caddy/sites`, which is empty. `import acme` gets a site's certificate the same way as LinkVault's, and `host.docker.internal` is the server itself:

```caddyfile
torrents.example.com {
	import acme
	reverse_proxy host.docker.internal:8080
}
```

Each name needs a local DNS record like LinkVault's. After changing the files: `docker exec linkvault-caddy-1 caddy reload --config /etc/caddy/Caddyfile`. A reload refuses a broken file and keeps the running sites, but the next time the container starts that file would keep LinkVault's site down as well.

### Publishing through a Cloudflare Tunnel

For a public instance on a host Cloudflare's proxy can't reach (the OpenStack VM got 522: something upstream dropped connections from Cloudflare's addresses), `cloudflared` connects out to Cloudflare instead and the host needs no open ports.

1. In the Cloudflare dashboard, Tunnels > Create Tunnel (type cloudflared), then add a route of type Published application: hostname `linkvault.example.com`, service `http://linkvault:3000`. Cloudflare creates the proxied CNAME itself; delete any A record with that name first.
2. In `.env`: `COMPOSE_PROFILES=tunnel`, `CLOUDFLARE_TUNNEL_TOKEN=<the tunnel's token>` and `NEXTAUTH_URL=https://linkvault.example.com/api/v1/auth`; `SITE_ADDRESS` isn't used. Then `docker compose --env-file .env -f deploy/compose.yaml up -d`.
3. Coming from Caddy, remove its container and certificates (`docker compose --env-file .env -f deploy/compose.yaml --profile caddy rm -sf caddy && docker volume rm linkvault_caddy_data linkvault_caddy_config`) and close ports 80 and 443 in the firewall.

Moving to another address means everyone signs in once more (cookies belong to the old address), the mobile app and the extension need the new server address, and the Google OAuth client needs the new callback URI (below); existing Drive connections keep working. With Caddy, an old address can stay in `SITE_ADDRESS` after the new one (comma-separated, e.g. `SITE_ADDRESS=linkvault.example.org, linkvault.example.com`), with `CANONICAL_HOST` set to the new host: Caddy then redirects pages there permanently, path and query kept, and keeps answering API requests on the old address, so the mobile app and the extension go on working until they're given the new one. Its certificate needs the token to reach both domains' zones.

## Redeploy

Run the rsync from step 1, then:

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml up -d --build && docker image prune -f'
```

### Upgrading from a version with the plain PostgreSQL image

The database now runs `linkvault-postgres`, built from `deploy/postgres`: the same `postgres:16-alpine` with the pgvector extension compiled in, for the chat. It's the same PostgreSQL on the same data folder, so nothing is converted: the redeploy builds the image (about a minute) and recreates the database container, and the app's next start creates the extension and the passage tables. Restoring a `pg_dump` taken since then needs this image too (the dump creates the extension).

### Upgrading from a version with the Node worker

The image now holds no Node: the Go server also runs the background jobs (preserving links with Chromium's headless shell and monolith, search indexing, RSS polling) and applies the database migrations itself when it starts, in place of `prisma migrate deploy`. Its migration records are Prisma's, so nothing changes in the database and `.env` stays as it is. Redeploy as above.

If a migration ever fails at start, the server refuses to start until it is marked rolled back; the error message gives the SQL for that, since the image has no Prisma CLI.

### Upgrading from a version without CADDY_SITES_DIR

Nothing to do: the redeploy recreates the Caddy container with the extra folder (empty unless `CADDY_SITES_DIR` is set), and LinkVault's site is unchanged.

### Upgrading from a version where Caddy always ran

Caddy now starts only with `COMPOSE_PROFILES=caddy`. Add that line to `.env` before redeploying, or the site stops being published.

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

## Chat with your bookmarks (optional)

With a model provider configured, the sidebar gets a Chat page: questions are answered from the user's own bookmarks, with numbered links to the bookmarks used. Each link is cut into passages (its title, address, note and tags, then its saved page text), and every passage gets an embedding, stored in PostgreSQL with pgvector. A question is matched both by embedding and by the full-text search words, and the best passages go to a chat model. Only links in collections the user can read are searched. Both models run at an OpenAI-compatible API, by default [DeepInfra](https://deepinfra.com/); the server only sends requests, so a Raspberry Pi is plenty.

```bash
CHAT_API_KEY=<the provider's API key>
# optional: CHAT_API_URL (default https://api.deepinfra.com/v1/openai), CHAT_MODEL (default Qwen/Qwen4-35B-A3B),
# CHAT_EMBEDDING_MODEL (default BAAI/bge-m3; it must make 1024-number vectors, and changing it indexes everything again),
# CHAT_RERANK_MODEL (default Qwen/Qwen3-Reranker-0.6B, off to answer from the search's order), CHAT_RERANK_URL (default https://api.deepinfra.com/v1/inference)
```

The administrator can choose other answering and reranking models under Server administration > Chat models, from DeepInfra's current list (with prices and context sizes); the choice is kept in the database and applies without a restart, and resetting it goes back to `CHAT_MODEL` / `CHAT_RERANK_MODEL`. An answering model must support JSON output and let reasoning be turned off.

Before the model reads them, the 40 best passages the search found are scored against the question by the reranking model, with the same key; if it fails or takes over 5 seconds, the chat answers from the search's order. That is about 16,000 tokens a question, $0.00016 with the 0.6B model. On 100 questions about this instance's links it put the right link first for 84 instead of 44 (MRR 0.87 against 0.59), in about a second; the 4B model ranked the same but slower, and ran past the 5-second limit for 13 of them. `linkvault-server chat eval` measures whether it helps on your own links: `--make 100 --out questions.json` has the chat model write questions from random passages, `--questions questions.json` reports how often their links are found with and without the reranking, its latency and its cost.

The passages and the questions go to the provider. Cost at DeepInfra's December 2026 prices: indexing 2,000 links with page text is about 10 million tokens of embeddings, $0.10; a question with its passages is about 5,000 tokens in and 300 out, a tenth of a cent. Links are indexed in the background once they are preserved, newest first, and again after an edit that changed what their passages are made from. The Chat page shows how many links are searchable by their page text.

The same provider files links. A link saved to Unorganized (from the Linkwarden mobile app or browser extension, which don't ask for a collection) gets a suggestion once it is indexed: the chat model picks one of the owner's collections (each shown with the titles of up to four of its newest links, since names like "Bookmarks" say little) and up to four of their existing tags, never new ones, and the ten nearest filed links vote by embedding. When the model is sure and the vote backs it (at least two of the ten nearest links are in that collection, with at least half the vote of the leading one: collections often overlap, like a "Python" under two parents), a link saved in the last day is moved there at once, with the suggested tags that one of the three nearest links also has; older or imported links in Unorganized only get suggestions. The link's details then show where it came from with Undo, and Unorganized lists the links filed in the last two weeks. Otherwise the details show the suggested collections and tags, one tap to move. `AUTO_FILE=false` keeps the suggestions without the moving. Editing any of your links, in any collection, has a Suggest button under the collection: it asks for the same suggestion there and then and offers it as choices for the collection and tags, saved with the form as usual. A suggestion sends the page's title, address, description and first 2,000 characters, with the collection names, their example titles and the tag names: about 15,000 tokens for 200 collections, a fifth of a cent.

On Android, installing the web app (Chrome menu > Add to home screen > Install) puts LinkVault in every app's share menu: the shared page opens a Save screen with the suggested collection and the likely tags already chosen, so saving is one tap, or another collection is picked first. It needs the web app signed in.

`linkvault-server links sort` does the same for a catch-all collection of older links, such as Unsorted (find its id in the address bar of its page). The collection itself is never suggested and its links don't vote. Each link whose suggestion is clear is moved, with the sure tags, and its details offer Undo; a link whose earlier filing was undone stays put. `--report` writes a Markdown list: the filed links by where they went, the rest by their best suggestion with the reason they stayed. `--dry-run` only reports.

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server links sort --collection 6 --report /tmp/sort.md'
```

Links saved without a reader view (an import with preservation off) are found by title and note only. `linkvault-server links recheck` fixes that for links saved since a date: it checks each one, deletes the dead ones (the domain no longer exists, HTTP 404 or 410, or the server refuses connections, on two checks three minutes apart), after writing them to a bookmarks file that Settings > Account > Import can read back, and queues the others for a reader view only. Pages that answer 403, 429, a server error or a timeout are kept: a browser may still get through.

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server links recheck --since 2020-01-01 --dry-run --report /tmp/recheck.tsv'
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server links recheck --since 2020-01-01 --deleted /tmp/deleted.html --report /tmp/recheck.tsv'
```

Copy the files out of the container with `docker cp linkvault-linkvault-1:/tmp/deleted.html .` before it's recreated.

A preserved web page (the single-file HTML) keeps one image per `<picture>` and srcset, the one a 1280-pixel window shows, and stores an image its styles repeat only once; news sites offer five to ten sizes of each photo, and inlining all of them made pages of 70–95 MB. `linkvault-server links slim` does the same to pages saved before, writing only those that get at least 32 KiB smaller (`--dry-run` only reports):

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server links slim --dry-run'
```

## Google Drive backup (optional)

Each user can connect their own Google Drive in Settings > Backup. Every night the server puts the user's backup file (the JSON of Export Data in Settings > Account) into a "LinkVault backup" folder on that Drive, keeping the newest `BACKUP_KEEP`, and mirrors the user's preserved files and avatar into its "files" folder, uploading only new and changed files. A file deleted in LinkVault stays on Drive for `BACKUP_KEEP` days. Users can also start a backup by hand. The app asks only for the `drive.file` scope: it sees nothing on the Drive but the files it created.

1. In the [Google Cloud console](https://console.cloud.google.com/), create a project (or pick one) and enable the **Google Drive API** (APIs & Services > Library).
2. Configure the OAuth consent screen (Google Auth Platform): user type **External**, app name "LinkVault", a support email, and the scope `https://www.googleapis.com/auth/drive.file` (Data Access). That scope is not sensitive, so Google doesn't have to verify the app. Under Branding, set the home page, the privacy policy and the authorized domain. Google needs the two pages publicly reachable, which a private instance isn't, so ours are a small static site: https://linkvault-info.mitrija.dev/ and `/privacy.html`, from the public repository `dkhilil/linkvault-site` on GitHub Pages. The authorized domain has to be a top private domain (`mitrija.dev`, verified in Google Search Console with a TXT record; Google refuses a name like `159-148-104-114.sslip.io`, for which it takes `sslip.io`). Don't upload a logo: a logo makes verification mandatory.
3. Set the publishing status to **In production** (Audience > Publish app); Google requires the home page and privacy policy for that. In "Testing", only the listed test users can connect, and Google expires their refresh tokens after 7 days, which stops the nightly backups. Until the branding is verified (Branding > Verify branding, after verifying the domain in Google Search Console with a TXT record), Google's consent page names the app by its domain rather than "LinkVault".
4. Create an OAuth client ID (Clients > Create client): type **Web application**, authorized redirect URI `<site origin>/api/v1/backup/google/callback`, e.g. `https://linkvault.example.com/api/v1/backup/google/callback` (the origin of `NEXTAUTH_URL`). To rotate its secret: Add secret, put it in `.env`, recreate the app container, check a backup, then disable and delete the old secret.
5. Add the client to `/opt/linkvault/.env` and recreate the app container:

   ```bash
   GOOGLE_DRIVE_CLIENT_ID=<client id>.apps.googleusercontent.com
   GOOGLE_DRIVE_CLIENT_SECRET=<client secret>
   # optional: BACKUP_SCHEDULE (cron, default "0 3 * * *" in the server's time zone; set TZ, e.g. TZ=Europe/Riga, for local time), BACKUP_KEEP (default 14)
   ```

The refresh tokens are stored encrypted with a key derived from `NEXTAUTH_SECRET`; changing the secret means users connect their Drive again. A user who removes LinkVault's access in their Google account sees the failed backup in Settings > Backup and connects again.

Restoring is a command run on the server, into the account of the user the backup belongs to, through the Drive connection that user made on this server. On a new server, the user first registers (or the administrator adds them) and connects the same Google account in Settings > Backup: the same OAuth client finds its folder again. Then:

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server backup restore --user <username> --dry-run'
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec linkvault linkvault-server backup restore --user <username>'
```

`--export <file name>` picks an older backup file instead of the newest. The restore brings back collections (with their nesting, icons and public sharing), links with their tags, pins and preserved files, and the avatar; links get new ids. Collection members, highlights, RSS subscriptions and settings are not restored. It refuses an account that already has links or collections, so nothing is ever doubled: if a restore stops partway (it reports how far it got), delete what it added and run it again.

## Server backup (optional)

The `backup` service backs up the whole instance every night: a `pg_dump` of the database (every user, setting and session), the `data/` folder (preserved files and avatars) and `.env`. It stores them as one snapshot in a [restic](https://restic.net/) repository, so the data is encrypted with `RESTIC_PASSWORD` before it leaves the server, and only new and changed data is uploaded. After each run it checks the repository. With S3 storage the preserved files are in the bucket, not in `data/`, and need the bucket's own backup.

Without `RESTIC_PASSWORD` nothing in the repository can be read: keep a copy away from the server (a password manager). It is the one secret a restore needs from elsewhere: the others are in the snapshot's `.env`, among them `NEXTAUTH_SECRET`, without which a restored instance signs everyone out and can't decrypt the Google Drive connections (each account would have to connect Drive again).

The repository should be append-only for the LinkVault server: it can add snapshots but not delete anything, so someone who takes over the server can't destroy the backups too. Old snapshots are then pruned on the backup host itself.

This instance keeps its repository on a second server at another provider (an Oracle Cloud VM), under a user whose ssh key can do one thing: run `rclone serve restic --append-only` on the repository.

1. On the backup host, install `rclone` and `restic` and create the user, with the LinkVault server's public key (step 2) tied to the append-only server:

   ```bash
   sudo apt install rclone restic
   sudo useradd -m -s /bin/bash linkvault-backup && sudo passwd -l linkvault-backup
   sudo install -d -m 700 -o linkvault-backup -g linkvault-backup /home/linkvault-backup/.ssh /home/linkvault-backup/restic
   echo 'restrict,command="/usr/bin/rclone serve restic --stdio --append-only /home/linkvault-backup/restic" <contents of id_ed25519.pub>' | sudo tee /home/linkvault-backup/.ssh/authorized_keys
   sudo chown linkvault-backup: /home/linkvault-backup/.ssh/authorized_keys && sudo chmod 600 /home/linkvault-backup/.ssh/authorized_keys
   sudo -u linkvault-backup sh -c 'mkdir -p ~/.config/rclone && touch ~/.config/rclone/rclone.conf'
   ```

   Retention runs there every Sunday at 05:00 as that user, with the restic password in a file only it can read (`/etc/linkvault-backup.pass`, mode 640, group `linkvault-backup`). `/etc/cron.d/linkvault-backup-prune`:

   ```bash
   0 5 * * 0 linkvault-backup restic -r /home/linkvault-backup/restic --password-file /etc/linkvault-backup.pass --cache-dir /home/linkvault-backup/.cache/restic forget --host linkvault --tag linkvault --keep-daily 7 --keep-weekly 4 --keep-monthly 12 --prune >> /home/linkvault-backup/prune.log 2>&1 && restic -r /home/linkvault-backup/restic --password-file /etc/linkvault-backup.pass --cache-dir /home/linkvault-backup/.cache/restic check >> /home/linkvault-backup/prune.log 2>&1
   ```

2. On the LinkVault server, the key, the backup host's host key and an ssh config go in `/etc/linkvault-backup/ssh` (root only; mounted into the container as `/root/.ssh`, change with `RESTIC_SSH_DIR`):

   ```bash
   sudo install -d -m 700 /etc/linkvault-backup /etc/linkvault-backup/ssh
   sudo ssh-keygen -t ed25519 -N "" -C linkvault-backup -f /etc/linkvault-backup/ssh/id_ed25519
   echo "<backup host IP> $(ssh <backup host> cat /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f1,2)" | sudo tee /etc/linkvault-backup/ssh/known_hosts
   printf 'Host *\n    BatchMode yes\n    UpdateHostKeys no\n    ServerAliveInterval 60\n' | sudo tee /etc/linkvault-backup/ssh/config
   sudo chmod 600 /etc/linkvault-backup/ssh/*
   ```

3. In `.env`, add `backup` to `COMPOSE_PROFILES` (here `COMPOSE_PROFILES=tunnel,backup`) and:

   ```bash
   RESTIC_REPOSITORY=rclone:
   RESTIC_RCLONE_PROGRAM=ssh linkvault-backup@<backup host IP>
   RESTIC_PASSWORD=<openssl rand -hex 32>
   # optional: RESTIC_SCHEDULE (cron, UTC, default "30 3 * * *")
   ```

   restic starts `RESTIC_RCLONE_PROGRAM`, and the forced command on the backup host serves the repository through it. Any other restic repository works too (an append-only REST server, S3 with object lock, Backblaze B2; set its credentials the way restic documents); prune it where it is kept.

4. `docker compose --env-file .env -f deploy/compose.yaml up -d --build backup`. The first run creates the repository. To run one now and see the snapshots:

   ```bash
   ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec -T backup backup.sh'
   ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml exec -T backup restic snapshots'
   ```

   Each run's output is in `docker compose ... logs backup`.

### Second copy on a local disk

`deploy/local-backup.sh <directory>` makes the same snapshot in a restic repository on another disk of the server (a USB drive), encrypted with the same `RESTIC_PASSWORD`, and keeps one snapshot a day for a week and one a week for a month. A failed SD card is then restored in minutes without the off-site download. The repository directory has to exist already, so a drive that isn't mounted makes the run fail instead of filling the system disk. Encrypted rather than plain files, so a drive that is also shared on the network, or gets lost, gives nothing away.

```bash
mkdir /media/crucial/linkvault-restic
/opt/linkvault/deploy/local-backup.sh --init /media/crucial/linkvault-restic
```

`/etc/cron.d/linkvault-local-backup`:

```bash
45 2 * * * root /opt/linkvault/deploy/local-backup.sh /media/crucial/linkvault-restic > /var/lib/home-updates/linkvault-local-backup.log 2>&1
```

### Restore from a backup

Rehearsed on 2026-12-15: the snapshot of that night (547 MiB: 3,063 links, 1,559 files) restored into a new database on another machine in about two minutes plus the image build, with sign-in, archives, search and the chat's passages working.

1. Get the newest snapshot into `/tmp/restore` (each holds `tmp/dump/linkvault.sql`, `data/` and `instance/.env`):
   - From the backup host, which needs nothing from the lost server: `sudo -u linkvault-backup restic -r /home/linkvault-backup/restic --password-file /etc/linkvault-backup.pass --cache-dir /home/linkvault-backup/.cache/restic restore latest --target /tmp/restore`, then copy `/tmp/restore` to the new server.
   - From the USB repository, on any machine with restic and the drive: `restic -r /media/crucial/linkvault-restic restore latest --target /tmp/restore` (it asks for `RESTIC_PASSWORD`).
2. Copy the checkout to the new server as in First deploy, then from `/tmp/restore` move `instance/.env` to the checkout's `.env` (mode 600; change `SITE_ADDRESS` and `NEXTAUTH_URL` if the address changes) and `data/` to the checkout's `data/`.
3. Load the dump into a database the app hasn't started on yet (the app would create empty tables first), then start everything:

   ```bash
   docker compose --env-file .env -f deploy/compose.yaml up -d --build postgres
   docker compose --env-file .env -f deploy/compose.yaml exec -T postgres psql -U postgres -q -v ON_ERROR_STOP=1 < /tmp/restore/tmp/dump/linkvault.sql
   docker compose --env-file .env -f deploy/compose.yaml up -d --build
   ```

   The app's migrations run at start, so a dump from an older version is brought up to date.
4. Check: sign in, open a preserved copy, search. Then delete `/tmp/restore`: it holds every account's data and the secrets unencrypted. On a new server, set up the backups again (steps 2 to 4 above, with a new ssh key on the backup host).

## Operations

- Logs: `docker compose --env-file .env -f deploy/compose.yaml logs -f linkvault`
- Data lives next to the checkout on the server: `data/` (preserved files) and `pgdata/` (PostgreSQL, including the search index). With Caddy, its certificates are in the `linkvault_caddy_data` volume.
- One-off database dump: `docker compose --env-file .env -f deploy/compose.yaml exec -T postgres pg_dump -U postgres postgres | gzip > linkvault-$(date +%F).sql.gz`. Nightly backups: see Server backup above.
- Every container restarts on failure and after a reboot (`restart: unless-stopped`).
- The app container writes no core dumps (`ulimits: core: 0`). A host that pipes them to a program (`kernel.core_pattern` starting with `|`, as with systemd-coredump on Ubuntu) dumps a crashed Chromium renderer anyway, whatever the limit, and LinkVault only notices the crash once the dump is written; `sysctl -w kernel.core_pattern=core` avoids that.
- Monthly, run `deploy/rebuild.sh` (from cron, say): it rebuilds the images on the newest base images and restarts what changed. That picks up fixes that come without a LinkVault change: Debian's packages (Chromium, fonts, curl), Go's patch releases, PostgreSQL 16's minor releases, Caddy and restic. If the new app image doesn't become healthy, it rolls back to the previous one (kept as `linkvault:prev`). It prints a line per step and exits 1 on failure.

## Teardown

```bash
ssh linkvault 'cd /opt/linkvault && docker compose --env-file .env -f deploy/compose.yaml down'
```

Add `-v` and delete `data/` and `pgdata/` to remove all data.
