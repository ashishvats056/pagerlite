# Build a static binary, then ship it on a minimal, non-root base image
# (includes CA certificates and time zone data). Final image is ~20 MB.
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/pagerlite ./cmd/pagerlite

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/pagerlite /usr/local/bin/pagerlite
WORKDIR /app
# Mount your pager.yaml at /app/pager.yaml and a volume at /app/data.
VOLUME ["/app/data"]
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/pagerlite"]
CMD ["serve", "-config", "/app/pager.yaml"]
