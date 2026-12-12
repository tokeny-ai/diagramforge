# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath \
    -gcflags="github.com/tokeny-ai/diagramforge/internal/ai=-l" \
    -gcflags="github.com/tokeny-ai/diagramforge/internal/asset=-l" \
    -ldflags="-s -w" \
    -o /out/diagramforge \
    ./cmd/diagramforge

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata wget \
    && adduser -D -u 10001 dfg \
    && mkdir -p /app/data \
    && chown -R dfg:dfg /app

WORKDIR /app
COPY --from=builder /out/diagramforge /usr/local/bin/diagramforge
USER dfg

EXPOSE 8088
ENTRYPOINT ["/usr/local/bin/diagramforge"]
CMD ["--addr=0.0.0.0:8088", "--data-dir=/app/data"]
