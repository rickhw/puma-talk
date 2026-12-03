FROM denoland/deno:2.9.8 AS deno
FROM node:24-bookworm-slim AS assets
WORKDIR /src
COPY . .
RUN npm run build
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=1 go build -trimpath -o /puma-server ./cmd/puma-server
FROM python:3.12-slim-bookworm
COPY --from=deno /usr/bin/deno /usr/local/bin/deno
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir 'yt-dlp[default]>=2026.1' \
 && useradd --uid 10001 --create-home puma
WORKDIR /app
COPY --from=build /puma-server /usr/local/bin/puma-server
COPY --from=assets /src/dist ./dist
COPY web ./web
COPY worker ./worker
COPY third_party ./third_party
COPY data ./seed/data
RUN mkdir -m 0700 /state && chown puma:puma /state
USER puma
ENV PUMA_ADDR=0.0.0.0:8080 PUMA_DATA_DIR=/state
EXPOSE 8080
ENTRYPOINT ["puma-server"]
