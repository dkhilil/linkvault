# ==============================================================================
# Stage 1: Monolith (single-file page archives)
# ==============================================================================
# Built on the same Debian release as the runtime, so it links against the
# runtime's libraries.
FROM docker.io/rust:1.96-trixie AS monolith-builder
ARG MONOLITH_VERSION=2.11.7
RUN set -eux && cargo install --locked monolith@${MONOLITH_VERSION}

# ==============================================================================
# Stage 2: Go server (the API, the web UI and the background jobs)
# ==============================================================================
FROM docker.io/golang:1.27-bookworm AS server-builder
WORKDIR /src
COPY apps/server/go.mod apps/server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY apps/server ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/linkvault-server ./cmd/linkvault

# ==============================================================================
# Stage 3: Web UI build (Node is needed only here)
# ==============================================================================
FROM node:22.23.4-bookworm-slim AS ui-builder

ENV YARN_HTTP_TIMEOUT=10000000
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
ENV PRISMA_HIDE_UPDATE_MESSAGE=1
WORKDIR /data

RUN corepack enable

# Copy only structure first for optimized caching
COPY package.json yarn.lock .yarnrc.yml ./
COPY apps/ui/package.json ./apps/ui/
COPY apps/web/package.json ./apps/web/
COPY packages/lib/package.json ./packages/lib/
COPY packages/prisma/package.json ./packages/prisma/
COPY packages/router/package.json ./packages/router/
COPY packages/types/package.json ./packages/types/

RUN --mount=type=cache,sharing=locked,target=/root/.yarn/berry/cache \
    yarn workspaces focus linkwarden @linkwarden/ui

# The UI imports the Prisma client's types and enums, hence the generate.
COPY . .
RUN yarn prisma:generate && \
    yarn web:build

# ==============================================================================
# Stage 4: Runtime: the Go server, Chromium and monolith; no Node
# ==============================================================================
FROM docker.io/debian:trixie-slim AS main-app
ARG DEBIAN_FRONTEND=noninteractive
WORKDIR /data

# Chromium's headless shell (what Playwright used: the smallest Chromium), the
# fonts Playwright installed with it so pages render the same, and curl for
# the health check.
RUN set -eux && \
    apt-get update && \
    apt-get install -yqq --no-install-recommends \
      ca-certificates curl chromium-headless-shell \
      fonts-liberation fonts-noto-color-emoji fonts-unifont fonts-ipafont-gothic \
      fonts-wqy-zenhei fonts-tlwg-loma-otf fonts-freefont-ttf && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

COPY --from=monolith-builder /usr/local/cargo/bin/monolith /usr/local/bin/monolith
COPY --from=server-builder /out/linkvault-server /usr/local/bin/linkvault-server
# The server runs from /data, where it reads the version (package.json), the
# email templates, the web UI and the database migrations it applies at start.
COPY package.json ./
COPY apps/server/templates ./apps/server/templates
COPY packages/prisma/migrations ./packages/prisma/migrations
COPY --from=ui-builder /data/apps/ui/dist ./apps/ui/dist

ENV PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH=/usr/bin/chromium-headless-shell

HEALTHCHECK --interval=30s \
            --timeout=5s \
            --start-period=10s \
            --retries=3 \
            CMD [ "/usr/bin/curl", "--silent", "--fail", "http://127.0.0.1:3000/" ]

EXPOSE 3000

CMD ["linkvault-server"]
