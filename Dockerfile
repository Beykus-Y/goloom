FROM node:24-bookworm-slim AS frontend
WORKDIR /src/web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.25-bookworm AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
ARG GOLOOM_BUILD_COMMIT=unknown
RUN case "$GOLOOM_BUILD_COMMIT" in *[!0-9a-f]* ) test "$GOLOOM_BUILD_COMMIT" = unknown ;; * ) test "${#GOLOOM_BUILD_COMMIT}" -eq 40 ;; esac && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/Beykus-Y/goloom/internal/goloom.buildCommit=$GOLOOM_BUILD_COMMIT" -o /goloom ./cmd/goloom

# Only the explicit sandbox-managed overlay builds this target. The web service
# below has neither the Docker CLI nor a Docker socket.
FROM backend AS broker-build
RUN CGO_ENABLED=0 go build -trimpath -o /sandboxd ./cmd/sandboxd

FROM docker:28-cli AS sandbox-broker
RUN mkdir -p /run/goloom-shell /app/workspaces && chown 10001:10001 /run/goloom-shell /app/workspaces && chmod 0750 /run/goloom-shell
COPY --from=broker-build /sandboxd /usr/local/bin/sandboxd
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/sandboxd"]

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg && rm -rf /var/lib/apt/lists/* && mkdir -p /app/workspaces /run/goloom-shell && chown 10001:10001 /app/workspaces /run/goloom-shell && chmod 0750 /run/goloom-shell
WORKDIR /app
COPY --from=backend /goloom /usr/local/bin/goloom
COPY --from=frontend /src/web/dist /app/web/dist
COPY skills/ /app/skills/
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/goloom"]
