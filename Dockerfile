# Build stage
FROM golang:1.27-alpine AS builder

RUN apk add --no-cache git gcc musl-dev

WORKDIR /app

COPY . .

# The CI builder (kaniko) stores what every RUN leaves behind, also in stages
# that are thrown away. So the Go build cache and the downloaded modules are
# deleted in the same RUN.
RUN export GOCACHE=/tmp/go-build && \
    go mod download && \
    CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -ldflags="-s -w" -o cloistr-email ./cmd/email/main.go && \
    rm -rf "$GOCACHE" "$(go env GOMODCACHE)"

# Runtime stage
FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /app

COPY --from=builder /app/cloistr-email .
COPY --from=builder /app/configs ./configs

EXPOSE 8080 9090

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget --quiet --tries=1 --spider http://localhost:9090/health || exit 1

CMD ["./cloistr-email"]
