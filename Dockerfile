# ---- Build stage ----
FROM golang:1.26-alpine AS builder

WORKDIR /app

# Cache dependency download layer separately
COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /app/server ./cmd/api
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /app/seed ./cmd/seed
# Built from goose's own module, so this project's go.mod does not govern its
# dependencies — the pin has to be advanced to pick up its transitive fixes.
# v3.27.3 moves google.golang.org/grpc from v1.80.0 to v1.82.1, clearing
# GHSA-hrxh-6v49-42gf (HIGH), which blocked the Trivy gate on 2026-07-26.
RUN go install github.com/pressly/goose/v3/cmd/goose@v3.27.3 && cp $GOPATH/bin/goose /app/goose

# ---- Run stage ----
FROM alpine:3.21

# ca-certificates: needed for TLS outbound calls (e.g. future integrations)
# tzdata: needed if time-zone-aware timestamps are required
RUN apk --no-cache add ca-certificates tzdata

RUN addgroup -g 1000 app && adduser -D -u 1000 -G app app

WORKDIR /app

COPY --from=builder /app/server .
COPY --from=builder /app/seed .
COPY --from=builder /app/goose .
COPY --from=builder /app/migrations ./migrations
COPY scripts/docker-entrypoint.sh ./entrypoint.sh
RUN chmod +x ./entrypoint.sh && chown -R app:app /app

USER app

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD wget -qO- http://localhost:8080/healthz || exit 1

ENTRYPOINT ["./entrypoint.sh"]
