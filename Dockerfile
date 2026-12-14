# syntax=docker/dockerfile:1

FROM golang:1.25-bookworm AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=0.1.0
ARG COMMIT=none
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags="-s -w -X github.com/aBITnav/csql/internal/version.Version=${VERSION} -X github.com/aBITnav/csql/internal/version.Commit=${COMMIT} -X github.com/aBITnav/csql/internal/version.BuildDate=${BUILD_DATE}" \
    -o /out/csql ./cmd/csql

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/csql /usr/local/bin/csql
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/csql"]
