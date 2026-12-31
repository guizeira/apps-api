# syntax=docker/dockerfile:1

# ---- builder ----
FROM golang:1.27-alpine AS build
WORKDIR /src
# modernc.org/sqlite is pure Go but needs a C toolchain for a tiny stub only
# on some platforms; alpine's musl-build base is enough here. CGO off keeps
# the final binary static.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/apps-api ./

# ---- runtime ----
FROM alpine:3.25
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata su-exec && \
    addgroup -S app && adduser -S -G app app && \
    mkdir -p /data && chown app:app /data
WORKDIR /app
COPY --from=build /out/apps-api /app/apps-api
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh
# NOTE: we run as root only long enough for entrypoint.sh to chown /data
# (docker volume mounts overlay the image's /data and lose its ownership),
# then su-exec drops to the `app` user before launching the binary.
EXPOSE 8080
ENV ADDR=:8080 APPS_API_TOKEN_DB=/data/tokens.db
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- http://localhost:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/entrypoint.sh", "/app/apps-api"]
