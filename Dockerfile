# Backend build stage
FROM golang:1.27-alpine AS backend-builder

# Install build dependencies
RUN apk add --no-cache git gcc musl-dev

WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build the application
RUN CGO_ENABLED=1 GOOS=linux go build -a -installsuffix cgo -o uptime-kabomba-server ./cmd/server

# Runtime stage
FROM alpine:latest

# Install runtime dependencies (chromium for page_change monitor, libcap for non-root ICMP ping)
RUN apk --no-cache add ca-certificates tzdata chromium libcap

WORKDIR /app

# Create non-root user and screenshot storage directory
RUN adduser -D -u 10001 appuser && \
    mkdir -p /app/data/screenshots && \
    chown -R appuser:appuser /app/data

# Copy binary from builder and grant cap_net_raw for unprivileged ICMP ping
COPY --from=backend-builder /app/uptime-kabomba-server .
RUN setcap cap_net_raw+ep ./uptime-kabomba-server

# Copy migrations from builder and ensure they are world-readable (but not writable) by appuser
COPY --from=backend-builder /app/migrations ./migrations
RUN chmod -R a+rX ./migrations

# Run as non-root user
USER appuser

# Expose port
EXPOSE 8080

# Health check (reads HEALTH_TOKEN from env internally so secret never appears in argv)
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD ["./uptime-kabomba-server", "-healthcheck"]

# Set environment variables
# METRICS_TOKEN, HEALTH_TOKEN, and POSTGRES_PASSWORD are intentionally NOT
# defaulted here: set them explicitly when running this image.
ENV CHROME_PATH=/usr/bin/chromium-browser \
    SCREENSHOT_STORAGE_PATH=/app/data/screenshots \
    DATABASE_TYPE=postgres \
    POSTGRES_HOST=postgres \
    POSTGRES_PORT=5432 \
    POSTGRES_DB=uptime \
    POSTGRES_USER=uptime \
    POSTGRES_SSLMODE=disable \
    PORT=8080

# Run the application
CMD ["./uptime-kabomba-server"]
