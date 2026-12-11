# Nightly off-site backup: pg_dump of the database plus the preserved files,
# stored with restic. Based on the same postgres image as the database so
# pg_dump always matches the server's major version.
FROM docker.io/postgres:16-alpine
RUN apk add --no-cache restic openssh-client-default
# /usr/local/bin comes before /usr/bin, so the restic wrapper is the one run.
COPY backup.sh entrypoint.sh restic /usr/local/bin/
ENTRYPOINT ["entrypoint.sh"]
