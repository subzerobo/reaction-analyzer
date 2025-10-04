# ---------- Stage 1: Build the Go binary ----------
# Use Alpine for a small static binary
FROM golang:1.25-alpine AS builder

WORKDIR /app

# Cache deps
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build a static binary
COPY . ./
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -o app ./main.go


# ---------- Stage 2: Alpine runtime with cron ----------
FROM alpine:3.20

WORKDIR /app

# Install tzdata + certs; crond comes with BusyBox
RUN apk add --no-cache tzdata ca-certificates && update-ca-certificates

# Default timezone (can be overridden at runtime)
ENV TZ=Europe/Amsterdam

# Copy app binary
COPY --from=builder /app/app /app/app

# Copy your scripts
# - run-pipeline.sh -> /app/bin/
# - crontab.root    -> /etc/crontabs/root  (BusyBox crond location)
# - entrypoint
RUN mkdir -p /app/bin
COPY cron/run-pipeline.sh /app/bin/run-pipeline.sh
COPY cron/crontab.root   /etc/crontabs/root
COPY docker-entrypoint.sh /docker-entrypoint.sh

# Permissions
RUN chmod +x /app/bin/run-pipeline.sh /docker-entrypoint.sh \
 && chmod 600 /etc/crontabs/root

# Expose the server port
EXPOSE 8080

# Single image, two roles: "server" (default) or "cron"
ENTRYPOINT ["/docker-entrypoint.sh"]
CMD ["server"]
