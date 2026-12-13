FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY internal/ ./internal/
COPY examples/embed.go examples/runquill-first-job.yml ./examples/
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
# Release builds name their registry so the runner image catalogue can offer the published OS variants.
ARG RELEASE_IMAGE=
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$VERSION -X main.releaseImage=$RELEASE_IMAGE" -o /out/runquill .

FROM docker:29-cli@sha256:4e60c31615e83523afbb59773b25d055c0da9edcd5f80a4c6a6eebad49de1a25
LABEL org.opencontainers.image.licenses="Apache-2.0"
RUN command -v ssh >/dev/null || apk add --no-cache openssh-client
COPY --from=build /out/runquill /usr/local/bin/runquill
COPY LICENSE /usr/share/licenses/runquill/LICENSE
ENTRYPOINT ["/usr/local/bin/runquill"]
