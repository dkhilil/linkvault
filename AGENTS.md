# AGENTS.md

LinkVault is a self-hosted bookmark manager and personal web archive that collects, reads, annotates and preserves webpages. It is a fork of Linkwarden v2.17.0 (AGPL-3.0, see `NOTICE.md`); billing, AI tagging, SSO, the mobile app and the browser extension were removed. Workspace package names keep the upstream `@linkwarden/*` scope so upstream changes can still be merged. This file is the orientation map for agents working in this repository: what the pieces are, how they talk to each other and which commands to run.

## Repository layout

Yarn 4 workspaces monorepo (`apps/*` and `packages/*`). No Turborepo; orchestration is plain root-level scripts.

### Apps

| Path | Workspace | What it is |
| --- | --- | --- |
| `apps/server` | (Go module) | Go HTTP server on port 3000: the whole REST API, the web UI build for every other path, and the background jobs (preservation, search indexing, RSS polling). Applies the Prisma migrations at start. Needs Go 1.27. |
| `apps/ui` | `@linkwarden/ui` | Web UI: Vite + React Router single-page app. Built into `apps/ui/dist`, which the Go server serves. |
| `apps/web` | `@linkwarden/web` | Playwright end-to-end tests (`e2e/`) against a running server. The folder used to be the Next.js server, which the Go server replaced; the name stayed to keep test paths stable. |

### Packages

Shared code, all plain TypeScript source with `main: index.ts` (no build step; consumers transpile them).

| Path | Workspace | What it is |
| --- | --- | --- |
| `packages/prisma` | `@linkwarden/prisma` | `schema.prisma`, migrations, generated client, seed. The single source of truth for the data model. |
| `packages/types` | `@linkwarden/types` | Shared TypeScript types (`global.ts` is the big one). |
| `packages/lib` | `@linkwarden/lib` | Client helpers: Zod schemas (`schemaValidation.ts`, mirrored by the Go server's `internal/validate`), constants, languages, format helpers. |
| `packages/router` | `@linkwarden/router` | TanStack Query hooks (`useLinks`, `useCollections`, `useTags`, ...) and the session hooks (`session.tsx`) used by the web UI. |

Dependency direction: `prisma` → `types` → `lib` → `router` → apps. Nothing in `packages/` imports from `apps/`.

## Architecture

### Request path (web)

1. The Go server (`apps/server`) serves the API:
   - sign-in: `/api/v1/session` (app sign-in tokens) and the web sign-in routes `/api/v1/auth/{csrf,session,callback/credentials,signout}`, which keep next-auth's protocol;
   - email: `/api/v1/auth/{forgot-password,reset-password,verify-email,request-verification-email}` (password reset links, email change links, verification codes; `internal/auth`, mails rendered from `apps/server/templates` by `internal/mail`);
   - settings: `/api/v1/config`, `/api/v1/logins`;
   - accounts: `/api/v1/tokens[/{id}]`, `/api/v1/users` (list, registration), `/api/v1/users/me`, `/api/v1/users/{id}` (account settings, password and email changes, deleting the account), `/api/v1/users/{id}/preference`, `/api/v1/public/users/{id}`;
   - tags and highlights: `/api/v1/tags[/{id}|/merge]`, `/api/v1/highlights[/{id}]`, `/api/v1/links/{id}/highlights`;
   - collections: `/api/v1/collections` (list, create), `/api/v1/collections/{id}` (read, update, delete), `/api/v1/dashboard`, `/api/v2/dashboard`, `/api/v1/public/collections/{id}`, `/api/v1/public/collections/tags`, `/api/v1/public/links/{id}`;
   - links: `/api/v1/links` (legacy list, create, bulk edit and delete), `/api/v1/links/{id}[/order|/archive]`, `/api/v1/links/archive`;
   - preserved files: `/api/v1/archives` (an uploaded file as a new link), `/api/v1/archives/{linkId}` (read or upload a format), `/api/v1/preserved/{token,view}` (signed URLs on the user content domain), `/api/v1/avatar/{id}` (`internal/archives`; image previews in `internal/preview`);
   - search: `/api/v1/search`, `/api/v1/public/collections/links` (PostgreSQL full-text search, `internal/search`; words match as prefixes, tokens with punctuation match literally);
   - RSS: `/api/v1/rss[/{id}]` (subscriptions; a new one's current items become links at once, read the way the RSS polling reads them), `/public/collections/{id}/rss` and `/api/v1/public/collections/{id}/rss` (a public collection's feed, the `rss` npm package's XML byte for byte) (`internal/rss`);
   - chat (`internal/chat`, only with `CHAT_API_KEY`, else 404): `/api/v1/chat` (POST a question, answered as server-sent events), `/api/v1/chat/threads` (the saved chats, `?q=` searches titles and messages), `/api/v1/chat/threads/{id}` (read with messages, rename/pin/refilter, delete), `/api/v1/chat/status`, `/api/v1/chat/models` (the administrator's choice of answering and reranking models from DeepInfra's model list, stored in `InstanceSetting`; the env vars are the defaults);
   - `/api/v1/getFavicon` (a site's icon from Google's or DuckDuckGo's favicon service, `internal/favicon`), `/api/v1/worker` and `/api/v1/worker/preservation` (the administrator's worker counts and re-preservation, `internal/worker`);
   - `/api/v1/migration` (`internal/migration`): the account as a backup file (GET) and imports (POST) of HTML bookmark files, LinkVault/Linkwarden backups and Wallabag, Omnivore and Pocket exports, read the way the Node importers read them (jsdom and himalaya for HTML, papaparse for CSV, JavaScript's rules for odd JSON); dates like `new Date()` via `js.ParseDate`.
   - Google Drive backup (`internal/backup`, only when `GOOGLE_DRIVE_CLIENT_ID`/`_SECRET` are set, else 404): `/api/v1/backup` (status), `/api/v1/backup/run` (back up now), `/api/v1/backup/google` (DELETE disconnects), `/api/v1/backup/google/{connect,callback}` (OAuth with the `drive.file` scope; the refresh token is stored AES-GCM encrypted). A nightly scheduler (`BACKUP_SCHEDULE`, one run per user across replicas through a Postgres advisory lock) uploads the user's export and mirrors their archives and avatar incrementally over Drive's REST API; `linkvault-server backup restore` restores it. DB tests run against `internal/backup/backuptest`, a fake Google.

   Every other path is the web UI (`internal/spa`, the build in `UI_DIR`, default `apps/ui/dist`): files of the build, `index.html` for client-side routes, `/assets/*` cached for a year, and 404 for `/api/*` paths no handler took. A trailing slash is redirected away (308), as Next.js did.

   Tokens and cookies are byte-compatible with next-auth v4 (`internal/nextauth`), so sessions and API keys issued by the earlier Next.js server keep working. Keep the response contract (status codes, messages word for word, JSON shape) that the official Linkwarden mobile app and browser extension rely on; users point them at LinkVault servers. Go conventions:
   - one package per area under `apps/server/internal/`, handlers get `*api.Deps` and register with `api.Handle` in `internal/server/server.go` (405 for other methods); `Deps.User` / `Deps.Token` authenticate (session cookie or API token);
   - permissions for shared collections go through `api.CollectionPermission`, `api.LinkPermission` and `api.AccessibleCollectionIDs`. Any new link or collection query must respect collection membership, not just ownership;
   - request bodies go through `internal/validate` schemas, each checked against the real zod schema in `packages/lib/schemaValidation.ts` by a `zodtest` case;
   - dates are `js.Time` (Prisma's JSON format), query numbers `js.Number` (JavaScript `Number()`);
   - files go through `Deps.Storage` (local folder or S3), outbound fetches of user-supplied URLs through `internal/safefetch`;
   - DB tests use `internal/api/apitest` and need `DATABASE_URL` with the Prisma schema applied.
2. Client components never call `axios` directly; they use the hooks in `packages/router`, which own cache keys, optimistic updates and invalidation rules.
3. The UI is a client-only app: no server rendering. Inside `apps/ui`, `@/` means `apps/ui/src`; inside `apps/web` (the e2e tests) it means `apps/web`.

### Background jobs (Go server)

The web app only records intent. The Go server runs the heavy lifting in background loops next to the HTTP server (interval from `ARCHIVE_SCRIPT_INTERVAL`, default 10s).

- At start, `internal/dbmigrate` applies the pending Prisma migrations of `packages/prisma/migrations` (what `prisma migrate deploy` does).
- `internal/preserve` claims unpreserved links fairly across users, drives a headless Chromium (`internal/browser`, outbound traffic through the SSRF-checking proxy `internal/ssrfproxy`) to produce a screenshot, PDF, readability text, preview image and single-file HTML (Rust `monolith` binary; before and after it, `SlimPage` keeps one image per `<picture>`/srcset, chosen for the capture window, and shares images the styles repeat through custom properties; `linkvault-server links slim` applies it to saved pages), and optionally pushes to the Wayback Machine. Unless the link's owner turned off "Hide cookies and ads", it first clears cookie banners with DuckDuckGo's autoconsent and hides ads with the ad blockers' filter lists, downloaded daily (`internal/pageclean`, `internal/adblock`). Artifacts go through `internal/storage`, so they land on disk or in S3.
- `internal/chat` (only with `CHAT_API_KEY`) keeps each preserved link's passages (`LinkPassage`: passage 0 its details, then its page text in pieces) and their embeddings (pgvector `vector(1024)`, HNSW cosine index) current, redoing a link when its `updatedAt` passes `LinkPassageSource.linkUpdatedAt` and its text hash or the model changed. Chats are saved (`ChatThread`, `ChatMessage`): `/api/v1/chat` stores the question in its thread (a new one without `threadId`) and answers it as server-sent events (thread, user, recalled, sources, deltas, title, done/error) from passages found by embedding and full-text words (reciprocal rank fusion), the best 40 then ordered by a reranking model (`CHAT_RERANK_MODEL`, Qwen3-Reranker-0.6B over DeepInfra's inference API; `off` disables it, and a failing or slow reranker leaves the fusion order), within the user's accessible collections (or the thread's collection), with the thread's last 10 turns verbatim and its running summary for older ones. An answer failing before any text takes its question back; a partial one is stored as stopped. After each answer a background job updates the thread's summary and its embedding; unless the user turned off `chatRecall` ("Use my earlier chats in answers"), questions recall the user's other threads whose summaries are nearest (`recall.go`, `recallMaxDistance`). New threads get a title from the model after their first answer; `/api/v1/chat/status` counts indexed links. Both models are called over an OpenAI-compatible API; DB tests use a fake provider. The `chat.Filer` loop gives each indexed link in a top-level Unorganized collection a `LinkSuggestion` (the owner's collections and existing tags, picked by the chat model, which sees each collection with a few of its link titles, and voted on by the nearest filed links) and, when both agree and the link is new (`AUTO_FILE`, on by default), moves it there (`links.Move`); `/api/v1/links/{id}/suggestion[/apply|/undo]`, `/api/v1/autofile/recent` and `/api/v1/autofile/suggest` (for the web app's share target, `/share`) serve them; `POST /api/v1/links/{id}/suggest` works one out on demand for any owned link (the edit form's Suggest button) without storing it. `linkvault-server links sort` (`Filer.Sort`) does the same for every link in a catch-all collection, which is left out of the targets, the votes and the examples, and files the clear ones (status `filed`, `filedFromId` the catch-all, so the link's Undo works; `/api/v1/autofile/recent` lists only links filed out of Unorganized). `linkvault-server links recheck` (`internal/linkcheck`) deletes dead links and queues the rest for a reader view. `linkvault-server chat eval` (`eval.go`) has the chat model write questions from sampled passages (`--make`) and reports link-level hit@k, MRR, latency and cost of retrieval with and without the reranker (`--questions`).
- `internal/searchindex` writes each link's PostgreSQL full-text vector (`Link."searchVector"`, built by the SQL function `link_search_vector`) whenever its `indexVersion` is behind `SEARCH_INDEX_VERSION` (null after its searchable data changed, or after the version is bumped to re-index everything). Search queries match that column. Go handlers that change searchable data refresh the vector in the same transaction.
- `internal/rss` polls the RSS subscriptions and adds their new items as links.

### Infrastructure dependencies

PostgreSQL 16 (Prisma; also full-text search, with the `unaccent` extension, and the chat's vectors, with `pgvector`: `deploy/postgres` builds the image), Chromium via Playwright plus the `monolith` binary (preservation), optional S3-compatible storage, optional SMTP.

## Commands

Run everything from the repo root. Root scripts wrap `dotenv --` so the root `.env` is loaded for you; running a workspace script directly usually will not see those vars.

**Setup**

```bash
yarn install            # also runs prisma generate via postinstall
yarn prisma:deploy      # apply migrations (use prisma:dev to create one)
```

**Develop**

```bash
yarn concurrently:dev   # UI (Vite, :5173) + Go server (:3000, with the background jobs); open :5173
yarn ui:dev             # UI only, localhost:5173, proxies /api to the Go server on :3000
yarn server:dev         # Go server only, localhost:3000 (serves apps/ui/dist if built)
yarn prisma:studio      # inspect the database
```

**Build and run production locally**

```bash
yarn web:build          # vite build of the web UI into apps/ui/dist
yarn server:build       # go build into apps/server/bin
yarn server:start       # Go server (API + web UI + background jobs) on :3000
yarn docker:build       # docker compose up --build (postgres + app)
```

**Prisma**

`yarn prisma:generate`, `yarn prisma:dev`, `yarn prisma:deploy`, `yarn prisma:studio`. Never hand-edit files in `packages/prisma/migrations/`.

**Test**

```bash
yarn test               # vitest (watch), unit tests colocated as *.test.ts
yarn coverage           # vitest run --coverage
yarn server:test        # Go tests; database tests need DATABASE_URL with the Prisma schema applied
yarn workspace @linkwarden/web e2e   # Playwright E2E in apps/web/e2e against :3000 (needs web:build, server:build and the server running)
```

**Other**: `yarn format` (Prettier across workspaces), `yarn workspace @linkwarden/ui typecheck`.

## Configuration

A single root `.env` feeds the Go server. `.env.sample` is the documented list and should be updated whenever a new variable is introduced. Variable names come from the Next.js era (`NEXTAUTH_URL`, `NEXTAUTH_SECRET`, `NEXT_PUBLIC_*`) and are kept so existing `.env` files keep working. Groups worth knowing: core (`DATABASE_URL`, `NEXTAUTH_URL`, `NEXTAUTH_SECRET`), storage (`STORAGE_FOLDER` or the `SPACES_*` S3 vars), the web UI build (`UI_DIR`), preservation limits and browser behaviour (`*_MAX_BUFFER`, `BROWSER_*`, `MAX_WORKERS`, `DISABLE_BROWSER`), search (`SEARCH_FILTER_LIMIT`, `INDEX_TAKE_COUNT`), SSRF controls (`ALLOW_PRIVATE_NETWORK_ACCESS`, `ALLOW_INSECURE_TLS`), and the Google Drive backup (`GOOGLE_DRIVE_CLIENT_ID`, `GOOGLE_DRIVE_CLIENT_SECRET`, `BACKUP_SCHEDULE`, `BACKUP_KEEP`). Relative paths are relative to the repository root, the server's working directory.

## Branching and CI

`main` is the only long-lived branch. CI in `.github/workflows/`: build, unit, integration and Playwright E2E checks on push and PR (`ci.yml`, areas defined in `.github/scripts/test-areas.mjs`), and release containers published to `ghcr.io/dkhilil/linkvault` on tag.

Translations live in `apps/ui/src/locales/<lang>/common.json`; the languages offered are listed in `packages/lib/languages.ts`. Add new keys to `en` first; other languages fall back to English for missing keys.

## Upstream

`upstream` is `https://github.com/linkwarden/linkwarden` (fetch only). Merge or cherry-pick upstream fixes from there; expect conflicts in the areas LinkVault removed (billing, AI, SSO, mobile, extension).

## Conventions

- Go for the server, TypeScript for the UI and packages (Prettier formatted, 2-space indent).
- Any outbound fetch of a user-supplied URL goes through the SSRF guards (`internal/safefetch`, and `internal/ssrfproxy` for the preservation browser). This is a security boundary; do not bypass it.
- Server endpoints belong in the Go server, client-side data access in a `packages/router` hook. Client-side helpers shared across the UI belong in `packages/lib`.
- UI is Tailwind plus DaisyUI with some Radix primitives. Prefer existing components in `apps/ui/src/components/` over new one-off ones.
- Styling and copy: plain, direct tone. When something is blocked by a site (paywalls, bot protection), describe it as that site's restriction.
