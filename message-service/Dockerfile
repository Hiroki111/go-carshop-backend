# ---- Build stage ----
FROM golang:1.27.1-alpine AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/message-service ./cmd/web
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/replay ./cmd/replay

# ---- Run stage ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates && \
    addgroup -S app && adduser -S app -G app
WORKDIR /app
COPY --from=builder /out/message-service .
COPY --from=builder /out/replay .
USER app
ENTRYPOINT ["./message-service"]