# syntax=docker/dockerfile:1

# ---- build -------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
# Pure Go (modernc.org/sqlite), so cross-compiling needs no C toolchain.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/kitchenowl-mcp ./cmd/kitchenowl-mcp \
 && mkdir -p /out/data

# ---- runtime -----------------------------------------------------------------
FROM gcr.io/distroless/static:nonroot

COPY --from=build /out/kitchenowl-mcp /usr/local/bin/kitchenowl-mcp
COPY --from=build --chown=65532:65532 /out/data /data

ENV MCP_LISTEN_ADDR=:8080 \
    MCP_DATABASE_URL=sqlite:///data/kitchenowl-mcp.db

EXPOSE 8080
VOLUME ["/data"]
USER nonroot:nonroot

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/usr/local/bin/kitchenowl-mcp", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/kitchenowl-mcp"]
CMD ["serve"]
