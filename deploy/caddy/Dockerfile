# Caddy with the Cloudflare DNS module, so it can get its certificate through
# a DNS challenge (CADDY_ACME=cloudflare): that works for a server nobody can
# reach from the Internet, such as one only on a home network or a VPN.
FROM docker.io/caddy:2-builder AS builder
RUN xcaddy build --with github.com/caddy-dns/cloudflare

FROM docker.io/caddy:2-alpine
COPY --from=builder /usr/bin/caddy /usr/bin/caddy
