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
- With a model provider (optional): chat with your bookmarks, and links saved to Unorganized filed into the right collection, or suggestions where to file them; editing any link can ask where it fits
- Save from any Android app's share menu once the web app is installed, with the collection and tags suggested
- Import from browser bookmarks, Linkwarden, Pocket, Omnivore and Wallabag; export to JSON
- Nightly backup of each user's links, collections, tags and preserved files to their own Google Drive (optional; see `DEPLOY.md`), restored with `linkvault-server backup restore`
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

The app listens on port 3000. Put it behind a reverse proxy with HTTPS before exposing it. [DEPLOY.md](./DEPLOY.md) describes a single-server setup published by Caddy with automatic HTTPS or through a Cloudflare Tunnel.

Full-text search runs in PostgreSQL. Upgrading from a version that used Meilisearch: remove the `meilisearch` service, then `docker compose up -d --remove-orphans`. After the first start the server indexes every link again in the background, so search finds older links only once it's done (Admin, Background jobs shows the progress). The `meili_data` folder and the `MEILI_*` settings can be deleted.

The server is written in Go (it used to be Next.js). Settings keep their old names (`NEXTAUTH_URL`, `NEXTAUTH_SECRET`, `NEXT_PUBLIC_*`), and existing sign-ins and API keys stay valid, so upgrading needs no changes to `.env`.

## Development

Yarn 4 monorepo plus a Go server.

| Path | What it is |
| --- | --- |
| `apps/server` | Go server on port 3000: the REST API under `/api`, the built web UI for every other path, and the background jobs: page preservation (headless Chromium + `monolith`), search indexing and RSS polling. Applies the database migrations at start |
| `apps/ui` | Web UI: Vite + React Router single-page app, built into `apps/ui/dist` |
| `apps/web` | Playwright end-to-end tests |
| `packages/prisma` | Database schema and migrations (PostgreSQL) |
| `packages/types`, `packages/lib`, `packages/router` | Shared types, helpers and TanStack Query hooks for the web UI |

Workspace package names keep the upstream `@linkwarden/*` scope so upstream changes can still be merged.

Needs Node 22, Yarn (via corepack) and Go 1.27.

```bash
yarn install
yarn prisma:deploy
yarn concurrently:dev   # UI on :5173, Go server (with the background jobs) on :3000
yarn test               # unit tests (vitest)
yarn server:test        # Go tests
```

## License

GNU Affero General Public License v3.0, the same as upstream. See [LICENSE.md](./LICENSE.md). If you run a modified LinkVault for other people over a network, you must offer them the source code of your version.
