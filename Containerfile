# throughline server image. The volume is the image user's home, and
# throughline creates its data directory (~/.throughline, mode 0700) inside
# it on first start, so `serve` and the admin commands run through
# `podman exec` need no --data-dir flag. A volume's own root takes the
# runtime's mode, which the data directory check would refuse.

# The build stage runs on the builder's native platform and cross-compiles
# for the target, so a multi-arch build needs no emulation. Both BuildKit and
# podman set BUILDPLATFORM, TARGETOS, and TARGETARCH.
FROM --platform=$BUILDPLATFORM cgr.dev/chainguard/go:latest AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/throughline ./cmd/throughline

FROM cgr.dev/chainguard/static:latest
COPY --from=build /out/throughline /usr/bin/throughline
USER 65532:65532
VOLUME /home/nonroot
EXPOSE 8770
ENTRYPOINT ["/usr/bin/throughline"]
CMD ["serve", "--listen", "0.0.0.0:8770"]
