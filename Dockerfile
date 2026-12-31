# Multi-stage build for LeapMailr Backend
# Go builds for other chips by itself, so this stage always runs on the build
# machine's own chip. Emulating another one is many times slower.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

# Install build dependencies (sorted alphanumerically)
RUN apk add --no-cache ca-certificates git tzdata

# Set working directory
WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY . .

# Build the application
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-w -s" -o leapmailr .

# Final stage - minimal runtime image
FROM alpine:latest

# Install runtime dependencies and create non-root user
RUN apk --no-cache add ca-certificates tzdata && \
  addgroup -g 1000 leapmailr && \
  adduser -D -u 1000 -G leapmailr leapmailr

# Set working directory
WORKDIR /app

# Copy binary from builder
COPY --from=builder /app/leapmailr .

# Change ownership
RUN chown -R leapmailr:leapmailr /app

# Switch to non-root user
USER leapmailr

# Expose port
EXPOSE 8080

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget --no-verbose --tries=1 --spider http://localhost:8080/health || exit 1

# Run the application
CMD ["./leapmailr"]
