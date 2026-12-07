<div align="center">
  <img src="./assets/logo.png" width="96" alt="LinkVault" />
  <h1>LinkVault</h1>
  <p>Self-hosted bookmark manager and personal web archive.</p>
</div>

LinkVault saves the pages you care about and keeps a copy of each one, so a link still works after the site changes or disappears. For every link it stores a screenshot, a PDF, a single-file HTML copy and a clean reader view, and indexes the text for full-text search.

LinkVault is a fork of [Linkwarden](https://github.com/linkwarden/linkwarden) v2.17.0 by Daniel (daniel31x13) and contributors. See [NOTICE.md](./NOTICE.md) for what changed.

## Features

- Screenshot, PDF, single-file HTML and reader-view copy of every saved page
- Reader view with highlights and notes
- Optional snapshot to the Wayback Machine (archive.org)
- Collections, sub-collections, tags and pinned links
- Shared collections with per-member permissions, and public sharing
- Full-text search, filters and sorting
- RSS subscriptions that save new articles automatically
- Import from browser bookmarks, Linkwarden, Pocket, Omnivore and Wallabag; export to JSON
- Image and PDF uploads, upload from SingleFile
- API keys and a REST API compatible with the Linkwarden v2.17 API
- User administration, light and dark themes, 15 languages

Removed compared to Linkwarden: the mobile app and browser extension sources, billing (Stripe, App Store, Google Play), team invitations, AI tagging, and SSO/OAuth sign-in. Sign-in is username and password only.

The official Linkwarden mobile app and browser extension still work against a LinkVault server: enter your server address and sign in with username and password.

## Running it

Requirements: Docker with Compose.

```bash
cp .env.sample .env
# Set NEXTAUTH_URL, NEXTAUTH_SECRET and POSTGRES_PASSWORD in .env
docker compose up -d
```

The app listens on port 3000. Put it behind a reverse proxy with HTTPS before exposing it. [DEPLOY.md](./DEPLOY.md) describes a single-server setup with Caddy and automatic HTTPS.

Full-text search runs in PostgreSQL. Upgrading from a version that used Meilisearch: remove the `meilisearch` service, then `docker compose up -d --remove-orphans`. After the first start the worker indexes every link again in the background, so search finds older links only once it's done (Admin, Background jobs shows the progress). The `meili_data` folder and the `MEILI_*` settings can be deleted.

## Development

Yarn 4 monorepo plus a Go server. The API is moving from Next.js to Go one endpoint at a time; the Go server sits in front and passes everything it doesn't handle yet to Next.js.

| Path | What it is |
| --- | --- |
| `apps/server` | Go server on port 3000: sign-in, sessions, settings, accounts and API keys, user settings, links, search, preserved files and uploads, tags, highlights, collections and dashboards so far; the rest (imports and exports, RSS, favicons, password reset, email verification, worker status) is proxied to Next.js |
| `apps/ui` | Web UI: Vite + React Router single-page app |
| `apps/web` | Next.js server on port 3001: the rest of the REST API under `/api/v1`, and the built UI |
| `apps/worker` | Background worker: page preservation (headless Chromium + `monolith`), search indexing, RSS polling |
| `packages/prisma` | Database schema and migrations (PostgreSQL) |
| `packages/types`, `packages/lib`, `packages/filesystem`, `packages/router` | Shared types, helpers, storage (local disk or S3) and TanStack Query hooks |

Workspace package names keep the upstream `@linkwarden/*` scope so upstream changes can still be merged.

Needs Node 22, Yarn (via corepack) and Go 1.27.

```bash
yarn install
yarn prisma:deploy
yarn concurrently:dev   # UI on :5173, Go server on :3000, Next.js on :3001, plus the worker
yarn test               # unit tests (vitest)
yarn server:test        # Go tests
```

## License

GNU Affero General Public License v3.0, the same as upstream. See [LICENSE.md](./LICENSE.md). If you run a modified LinkVault for other people over a network, you must offer them the source code of your version.
