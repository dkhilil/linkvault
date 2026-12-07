# AGENTS.md

LinkVault is a self-hosted bookmark manager and personal web archive that collects, reads, annotates and preserves webpages. It is a fork of Linkwarden v2.17.0 (AGPL-3.0, see `NOTICE.md`); billing, AI tagging, SSO, the mobile app and the browser extension were removed. Workspace package names keep the upstream `@linkwarden/*` scope so upstream changes can still be merged. This file is the orientation map for agents working in this repository: what the pieces are, how they talk to each other and which commands to run.

## Repository layout

Yarn 4 workspaces monorepo (`apps/*` and `packages/*`). No Turborepo; orchestration is plain root-level scripts.

### Apps

| Path | Workspace | What it is |
| --- | --- | --- |
| `apps/server` | (Go module) | Go HTTP server in front of everything, on port 3000. Serves the endpoints ported to Go so far and reverse-proxies the rest to Next.js on 127.0.0.1:3001. Needs Go 1.27. |
| `apps/ui` | `@linkwarden/ui` | Web UI: Vite + React Router single-page app. Built into `apps/web/public`. |
| `apps/web` | `@linkwarden/web` | Next.js (Pages Router) server: the REST API not yet in Go, and the built UI as static files (every non-`/api` path falls back to `index.html`). |
| `apps/worker` | `@linkwarden/worker` | Long-running Node/tsx process. Preservation, search indexing, RSS polling, data migrations. |

### Packages

Shared code, all plain TypeScript source with `main: index.ts` (no build step; consumers transpile them).

| Path | Workspace | What it is |
| --- | --- | --- |
| `packages/prisma` | `@linkwarden/prisma` | `schema.prisma`, migrations, generated client, seed. The single source of truth for the data model. |
| `packages/types` | `@linkwarden/types` | Shared TypeScript types (`global.ts` is the big one). |
| `packages/lib` | `@linkwarden/lib` | Server and client helpers: Zod schemas (`schemaValidation.ts`), constants, SSRF guards (`ssrf.ts`, `safeFetch.ts`), mailer, RSS handling, format helpers. |
| `packages/filesystem` | `@linkwarden/filesystem` | Storage abstraction. Writes to local disk or S3-compatible object storage depending on whether S3 env vars are set. |
| `packages/router` | `@linkwarden/router` | TanStack Query hooks (`useLinks`, `useCollections`, `useTags`, ...) and the session hooks (`session.tsx`) used by the web UI. |

Dependency direction: `prisma` → `types` → `lib`/`filesystem` → `router` → apps. Nothing in `packages/` imports from `apps/`.

## Architecture

### Request path (web)

1. The Go server (`apps/server`) answers first. Ported so far:
   - sign-in: `/api/v1/session` (app sign-in tokens) and the web sign-in routes `/api/v1/auth/{csrf,session,callback/credentials,signout}`, which keep next-auth's protocol;
   - settings: `/api/v1/config`, `/api/v1/logins`;
   - accounts: `/api/v1/tokens[/{id}]`, `/api/v1/users` (list, registration), `/api/v1/users/me`, `/api/v1/users/{id}` (account settings, password and email changes, deleting the account), `/api/v1/users/{id}/preference`, `/api/v1/public/users/{id}`;
   - tags and highlights: `/api/v1/tags[/{id}|/merge]`, `/api/v1/highlights[/{id}]`, `/api/v1/links/{id}/highlights`;
   - collections: `/api/v1/collections` (list, create), `/api/v1/collections/{id}` (read, update, delete), `/api/v1/dashboard`, `/api/v2/dashboard`, `/api/v1/public/collections/{id}`, `/api/v1/public/collections/tags`, `/api/v1/public/links/{id}`;
   - links: `/api/v1/links` (legacy list, create, bulk edit and delete), `/api/v1/links/{id}[/order|/archive]`, `/api/v1/links/archive`;
   - preserved files: `/api/v1/archives` (an uploaded file as a new link), `/api/v1/archives/{linkId}` (read or upload a format), `/api/v1/preserved/{token,view}` (signed URLs on the user content domain), `/api/v1/avatar/{id}` (`internal/archives`; image previews in `internal/preview`);
   - search: `/api/v1/search`, `/api/v1/public/collections/links` (PostgreSQL full-text search, `internal/search`; words match as prefixes, tokens with punctuation match literally).

   Its tokens and cookies are byte-compatible with next-auth v4 (`internal/nextauth`), so Next routes still authenticate Go-issued sessions and the reverse. When porting an endpoint: add it in Go, delete the Next route in the same change, and keep the response contract (status codes, messages, JSON shape) the mobile app and extension rely on. Go conventions:
   - handlers get `*api.Deps` and register with `api.Handle` (405 for other methods, so a deleted Next route can't be reached through the proxy); `Deps.User` / `Deps.Token` are `verifyUser` / `verifyToken`; permission helpers mirror `getPermission` and `getAccessibleCollectionIds`;
   - request bodies go through `internal/validate` schemas, each checked against the real zod schema by a `zodtest` case;
   - dates are `js.Time` (Prisma's JSON format), query numbers `js.Number` (JavaScript `Number()`);
   - DB tests use `internal/api/apitest` and need `DATABASE_URL` with the Prisma schema applied.
2. `apps/web/pages/api/v1/**` (plus a small `v2/` for the new dashboard) are thin Next API route handlers. They authenticate via `verifyUser` / `getTokenFromRequest` (session cookie or API token), parse and coerce query params, and check demo mode. The `/api/v1` contract must stay compatible with the official Linkwarden mobile app and browser extension, which users point at LinkVault servers.
3. Business logic lives in `apps/web/lib/api/controllers/<resource>/`. Routes stay dumb; controllers return `{ status, response }`.
4. Permissions for shared collections go through `apps/web/lib/api/getPermission.ts` and `getAccessibleCollectionIds.ts`. Any new link or collection query must respect collection membership, not just ownership.
5. Client components never call `axios` directly; they use the hooks in `packages/router`, which own cache keys, optimistic updates and invalidation rules.
6. The UI is a client-only app: no server rendering, no Next.js imports in `apps/ui` or `packages/router`. Inside `apps/ui`, `@/` means `apps/ui/src`; inside `apps/web` it means `apps/web`.

### Preservation path (worker)

The web app only records intent. The worker does the heavy lifting.

- `apps/worker/index.ts` is a supervisor that respawns `worker.ts` on exit.
- `worker.ts` runs the migration worker once, then starts the loops: `linkProcessing`, `linkIndexing`, `rssPolling` (interval from `ARCHIVE_SCRIPT_INTERVAL`, default 10s).
- `linkProcessing` claims a batch of unpreserved links (`lib/getLinkBatch.ts`, `getLinkBatchFairly.ts` spreads work across users), drives a headless Chromium through `lib/preservationScheme/*` to produce a screenshot, PDF, readability text, preview image and single-file HTML (Rust `monolith` binary), and optionally pushes to the Wayback Machine.
- Artifacts are written through `@linkwarden/filesystem`, so they land on disk or in S3 without the callers caring.
- `linkIndexing` writes each link's PostgreSQL full-text vector (`Link."searchVector"`, built by the SQL function `link_search_vector`) whenever its `indexVersion` is behind `SEARCH_INDEX_VERSION` (null after its searchable data changed, or after the version is bumped to re-index everything). Search queries match that column. Go handlers that change searchable data refresh the vector in the same transaction (`internal/searchindex`).

### Infrastructure dependencies

PostgreSQL (Prisma; also full-text search, with the `unaccent` extension), Chromium via Playwright plus the `monolith` binary (preservation), optional S3-compatible storage, optional SMTP.

## Commands

Run everything from the repo root. Root scripts wrap `dotenv --` so the root `.env` is loaded for you; running a workspace script directly usually will not see those vars.

**Setup**

```bash
yarn install            # also runs prisma generate via postinstall + patch-package
yarn prisma:deploy      # apply migrations (use prisma:dev to create one)
```

**Develop**

```bash
yarn concurrently:dev   # UI (Vite, :5173) + Go server (:3000) + Next API (:3001) + worker; open :5173
yarn ui:dev             # UI only, localhost:5173, proxies /api to the Go server on :3000
yarn server:dev         # Go server only, localhost:3000, proxies the rest to :3001
yarn web:dev            # Next API only, localhost:3001
yarn worker:dev         # worker only, tsx watch
yarn prisma:studio      # inspect the database
```

**Build and run production locally**

```bash
yarn web:build          # vite build into apps/web/public, then next build
yarn server:build       # go build into apps/server/bin
yarn concurrently:start # Go server + Next + worker in production mode, on :3000
yarn docker:build       # docker compose up --build (postgres + app)
```

Note: `yarn web:build` writes into `apps/web/.next`, which will disturb a `yarn web:start` already serving from it.

**Prisma**

`yarn prisma:generate`, `yarn prisma:dev`, `yarn prisma:deploy`, `yarn prisma:studio`. Never hand-edit files in `packages/prisma/migrations/`.

**Test**

```bash
yarn test               # vitest (watch), unit tests colocated as *.test.ts
yarn coverage           # vitest run --coverage
yarn server:test        # Go tests; database tests need DATABASE_URL with the Prisma schema applied
yarn workspace @linkwarden/web e2e   # Playwright E2E in apps/web/e2e against :3000 (needs web:build, server:build and both servers running)
```

**Other**: `yarn format` (Prettier across workspaces), `yarn workspace @linkwarden/worker typecheck`, `yarn workspace @linkwarden/ui typecheck`.

## Configuration

A single root `.env` feeds every workspace. `.env.sample` is the documented list and should be updated whenever a new variable is introduced. Groups worth knowing: core (`DATABASE_URL`, `NEXTAUTH_URL`, `NEXTAUTH_SECRET`), storage (`STORAGE_FOLDER` or the `SPACES_*` S3 vars), preservation limits and browser behaviour (`*_MAX_BUFFER`, `BROWSER_*`, `MAX_WORKERS`, `DISABLE_BROWSER`), search (`SEARCH_FILTER_LIMIT`, `INDEX_TAKE_COUNT`), and SSRF controls (`ALLOW_PRIVATE_NETWORK_ACCESS`, `ALLOW_INSECURE_TLS`).

## Branching and CI

`main` is the only long-lived branch. CI in `.github/workflows/`: build, unit, integration and Playwright E2E checks on push and PR (`ci.yml`, areas defined in `.github/scripts/test-areas.mjs`), and release containers published to `ghcr.io/hankeybannister/linkvault` on tag.

Translations live in `apps/ui/src/locales/<lang>/common.json`; the languages offered are listed in `packages/lib/languages.ts`. Add new keys to `en` first; other languages fall back to English for missing keys.

## Upstream

`upstream` is `https://github.com/linkwarden/linkwarden` (fetch only). Merge or cherry-pick upstream fixes from there; expect conflicts in the areas LinkVault removed (billing, AI, SSO, mobile, extension).

## Conventions

- TypeScript throughout, Prettier formatted, 2-space indent.
- Validate request bodies with the Zod schemas in `packages/lib/schemaValidation.ts` rather than ad-hoc checks.
- Any outbound fetch of a user-supplied URL goes through `safeFetch` / the SSRF helpers. This is a security boundary; do not bypass it.
- Server-side data access belongs in a controller under `apps/web/lib/api/controllers/`, client-side data access in a `packages/router` hook. Logic shared by the web app and the worker belongs in `packages/lib`, not in `apps/web`.
- UI is Tailwind plus DaisyUI with some Radix primitives. Prefer existing components in `apps/ui/src/components/` over new one-off ones.
- Styling and copy: plain, direct tone. When something is blocked by a site (paywalls, bot protection), describe it as that site's restriction.
