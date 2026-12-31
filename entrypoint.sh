#!/bin/sh
# Entrypoint for apps-api. When /data is mounted from a fresh docker volume,
# docker mounts it over the image's /data directory, which loses the
# chown done at build time. We fix the ownership here as root and then
# drop to the unprivileged user before exec'ing the binary.
set -eu

# chown only if we can see root — the image's USER is set to 'app' in the
# normal path, but when launched via `su-exec` for a chown bootstrap we
# start as root. If already non-root, skip (nothing we can do anyway).
if [ "$(id -u)" = "0" ]; then
    chown -R app:app /data
    exec su-exec app:app "$@"
fi

exec "$@"
