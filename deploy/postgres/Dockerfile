# PostgreSQL 16 with pgvector, for the chat's passage vectors. Built on the
# same Alpine image the database always used, so an existing data folder keeps
# its collation (switching to the Debian-based pgvector image would change it
# and leave text indexes to be rebuilt).
FROM docker.io/postgres:16-alpine
ARG PGVECTOR_VERSION=v0.8.7
# OPTFLAGS="" builds for the generic CPU rather than the build host's (no
# -march=native); with_llvm=no skips the JIT bitcode, which needs clang.
RUN apk add --no-cache --virtual .build-deps build-base git \
	&& git clone --depth 1 --branch "$PGVECTOR_VERSION" https://github.com/pgvector/pgvector.git /tmp/pgvector \
	&& make -C /tmp/pgvector OPTFLAGS="" with_llvm=no \
	&& make -C /tmp/pgvector OPTFLAGS="" with_llvm=no install \
	&& rm -rf /tmp/pgvector \
	&& apk del .build-deps
