# ==============================================================================
# Stage 1: Monolith Builder
# ==============================================================================
FROM docker.io/rust:1.96-bookworm AS monolith-builder
ARG MONOLITH_VERSION=2.11.7
RUN set -eux && cargo install --locked monolith@${MONOLITH_VERSION}

# ==============================================================================
# Stage 2: Go server (the API and the web UI)
# ==============================================================================
FROM docker.io/golang:1.27-bookworm AS server-builder
WORKDIR /src
COPY apps/server/go.mod apps/server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY apps/server ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/linkvault-server ./cmd/linkvault

# ==============================================================================
# Stage 3: Node dependencies and the web UI build
# ==============================================================================
FROM node:22.23.4-bookworm-slim AS app-builder

ENV YARN_HTTP_TIMEOUT=10000000
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
ENV PRISMA_HIDE_UPDATE_MESSAGE=1
# The browser is installed in the final stage.
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
WORKDIR /data

RUN corepack enable

# Copy only structure first for optimized caching
COPY package.json yarn.lock .yarnrc.yml ./
COPY apps/ui/package.json ./apps/ui/
COPY apps/web/package.json ./apps/web/
COPY apps/worker/package.json ./apps/worker/
COPY packages/filesystem/package.json ./packages/filesystem/
COPY packages/lib/package.json ./packages/lib/
COPY packages/prisma/package.json ./packages/prisma/
COPY packages/router/package.json ./packages/router/
COPY packages/types/package.json ./packages/types/

# Install everything needed to build
RUN --mount=type=cache,sharing=locked,target=/root/.yarn/berry/cache \
    yarn workspaces focus linkwarden @linkwarden/ui @linkwarden/worker

# Copy source and build the UI into apps/ui/dist
COPY . .
RUN yarn prisma:generate && \
    yarn web:build

# Keep only what the worker needs at runtime
RUN yarn workspaces focus --production linkwarden @linkwarden/worker && \
    yarn cache clean

# ==============================================================================
# Stage 4: Final Runtime
# ==============================================================================
FROM node:22.23.4-bookworm-slim AS main-app
ENV NODE_ENV=production
ENV PRISMA_HIDE_UPDATE_MESSAGE=1
# Stable, copyable browser location shared by install and runtime
ENV PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
ARG DEBIAN_FRONTEND=noninteractive
WORKDIR /data

# Copy the Rust monolith binary
COPY --from=monolith-builder /usr/local/cargo/bin/monolith /usr/local/bin/monolith
# The Go server runs from /data, where it reads the version (package.json),
# the email templates (apps/server/templates) and the web UI (apps/ui/dist).
COPY --from=server-builder /out/linkvault-server /usr/local/bin/linkvault-server

# Install minimal runtime system utilities
# procps provides `ps`, which concurrently -k needs to manage child processes
RUN set -eux && \
    apt-get update && \
    apt-get install -yqq --no-install-recommends curl ca-certificates openssl procps && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Copy ONLY the clean production assets from Stage 3
COPY --from=app-builder /data/node_modules ./node_modules
COPY --from=app-builder /data/package.json /data/yarn.lock /data/.yarnrc.yml ./
COPY --from=app-builder /data/apps/worker ./apps/worker
COPY --from=app-builder /data/apps/ui/dist ./apps/ui/dist
COPY --from=app-builder /data/packages ./packages
COPY apps/server/templates ./apps/server/templates
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable && corepack install

# Generate the worker's Prisma client here, where OpenSSL is installed: the
# builder has none, so "native" there resolves to the OpenSSL 1.1 engine,
# which this image can't load.
RUN /data/node_modules/.bin/prisma generate --schema=/data/packages/prisma/schema.prisma

# Install only the Chromium headless shell (Playwright's smallest browser) plus
# the shared libraries it needs at runtime. Full Chromium is not required.
RUN set -eux && \
    export PATH=/data/node_modules/.bin:$PATH && \
    apt-get update && \
    playwright install --with-deps chromium-headless-shell && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

HEALTHCHECK --interval=30s \
            --timeout=5s \
            --start-period=10s \
            --retries=3 \
            CMD [ "/usr/bin/curl", "--silent", "--fail", "http://127.0.0.1:3000/" ]

EXPOSE 3000

# The Go server listens on 3000; the worker preserves pages in the background.
CMD ["sh", "-c", "export PATH=/data/node_modules/.bin:$PATH && prisma migrate deploy --schema=/data/packages/prisma/schema.prisma && exec concurrently -k -n server,worker \"cd /data && exec linkvault-server\" \"cd /data/apps/worker && exec tsx worker.ts\""]
