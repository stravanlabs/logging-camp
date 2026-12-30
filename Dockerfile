# Base images are pinned by digest, so a build always uses the exact image
# that was reviewed. Dependabot proposes updates after the waiting period in
# CONTRIBUTING.md.

# The build stage runs on the build machine's own CPU and cross-compiles for
# the target, so images for other CPUs build without emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
# The day of the commit, such as 2026-12-29, for checking license keys.
ARG RELEASED=
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.released=${RELEASED}" -o /loggingcamp ./cmd/loggingcamp
# An empty folder for the data, owned by the image's non-root user. The image
# has no shell to create it.
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.title="Logging Camp" \
      org.opencontainers.image.description="Self-hosted monitoring in one binary: host metrics, logs, traces, uptime checks and alerts." \
      org.opencontainers.image.source="https://github.com/stravanlabs/logging-camp" \
      org.opencontainers.image.licenses="Elastic-2.0"
COPY LICENSE THIRD_PARTY_NOTICES.txt /usr/share/doc/loggingcamp/
COPY --from=build /loggingcamp /loggingcamp
# The server keeps its database and log files here by default. Mount a volume
# on /data to keep them.
COPY --from=build --chown=65532:65532 /data /data
WORKDIR /data
ENTRYPOINT ["/loggingcamp"]
