# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS builder
WORKDIR /src

RUN apk add --no-cache git ca-certificates

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=1.0.0
ARG COMMIT=dev
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags "-s -w -X github.com/aBITnav/csql/internal/version.Version=${VERSION} -X github.com/aBITnav/csql/internal/version.Commit=${COMMIT} -X github.com/aBITnav/csql/internal/version.Date=${BUILD_DATE}" \
    -o /out/csql ./cmd/csql

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/aBITnav/csql" \
      org.opencontainers.image.description="Zero-config Google Cloud SQL CLI, guardrailed MCP server, DBA safety suite & sidecar proxy" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder /out/csql /usr/local/bin/csql

USER 65532:65532
EXPOSE 5432 5433 9090

ENTRYPOINT ["/usr/local/bin/csql"]
CMD ["--help"]
