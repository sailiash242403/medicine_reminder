# Stage 1: Build
FROM golang:1.27.5-alpine3.25 AS builder

WORKDIR /app


RUN apk add --no-cache ca-certificates tzdata && \
    apk upgrade --no-cache

COPY go.mod go.sum ./

RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o medicine-reminder .

# Stage 2: Runtime
FROM alpine:3.25

RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /app/medicine-reminder .

EXPOSE 8443

USER 10001:10001

ENTRYPOINT ["./medicine-reminder"]
