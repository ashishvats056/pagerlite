# Build a static binary, then ship it on a minimal, non-root base image
# (includes CA certificates and time zone data). Final image is the binary plus about 2 MB.
# The build stage runs on the builder's own platform and cross-compiles
# (fast; no emulation when building the arm64 image on an amd64 machine).
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/pagerlite ./cmd/pagerlite
# The runtime image has no shell, so the data directory is made here. A new
# named volume copies this directory's owner (nonroot, uid 65532).
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/pagerlite /usr/local/bin/pagerlite
COPY --from=build --chown=65532:65532 /out/data /app/data
WORKDIR /app
# Mount your pager.yaml at /app/pager.yaml and a volume at /app/data.
VOLUME ["/app/data"]
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/pagerlite"]
CMD ["serve", "-config", "/app/pager.yaml"]
