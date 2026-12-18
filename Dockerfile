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
RUN CGO_ENABLED=0 go build -trimpath -o /goloom ./cmd/goloom

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* && mkdir -p /app/workspaces && chown 10001:10001 /app/workspaces
WORKDIR /app
COPY --from=backend /goloom /usr/local/bin/goloom
COPY --from=frontend /src/web/dist /app/web/dist
COPY skills/ /app/skills/
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/goloom"]
