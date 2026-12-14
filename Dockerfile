# syntax=docker/dockerfile:1
# cr1000-pinholes (cmd/cr1000-pinholes), a static binary on distroless.
#
# docker-publish.yml builds from the git tree with docker/github-builder,
# which skips .dockerignore and strips .git, so nothing here depends on either.

# The Go release go.mod names, at its newest patch release. Dependabot bumps it.
FROM docker.io/library/golang:1.27.5 AS build
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# amd64 builds for x86-64-v3, the minimum CPU level of every amd64 host that
# runs it; arm64 for the baseline.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
  CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOAMD64="${TARGETVARIANT:-v1}" \
  go build -trimpath -ldflags="-s -w" -o /out/cr1000-pinholes ./cmd/cr1000-pinholes

# Distroless's static image, Debian 13, as the nonroot user. Its tag follows
# the Debian release, as debian:trixie-slim does.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/cr1000-pinholes /cr1000-pinholes
ENTRYPOINT ["/cr1000-pinholes"]
