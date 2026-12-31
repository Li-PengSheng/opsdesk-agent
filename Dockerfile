# Multi-stage Go image shared by the demo init, api, and worker services.
FROM golang:1.27.5 AS build

WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux

# Download modules in a separate layer so source edits keep the dependency cache.
COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN mkdir -p /out && \
    go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api && \
    go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker && \
    go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate && \
    go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed

FROM alpine:3.22 AS runtime

# Preserve CA roots for real OpenAI-compatible HTTPS calls when explicitly configured.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

RUN addgroup -S -g 10001 opsdesk && \
    adduser -S -u 10001 -G opsdesk -h /app opsdesk

WORKDIR /app
COPY --from=build /out/api /out/worker /out/migrate /out/seed /app/
COPY db/migrations ./db/migrations
COPY testdata/scenarios ./testdata/scenarios

USER opsdesk
EXPOSE 8080

# The binary runs as PID 1 in exec form so SIGTERM reaches its graceful shutdown path.
CMD ["/app/api"]
