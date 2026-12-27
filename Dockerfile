# Web UI: built here and embedded into agentd. NPM_REGISTRY points at a mirror where npmjs.org is closed.
# Both build stages run on the machine that builds and make the program for TARGETOS and TARGETARCH, so an
# image for another processor needs no emulation.
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
ARG NPM_REGISTRY=https://registry.npmjs.org/
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund --registry="${NPM_REGISTRY}"
COPY web/ ./
COPY learn/ ../learn/
RUN mkdir -p ../internal/webui/dist && npm run build

FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ ./cmd/...

# CLI for CI jobs (agentctl validate, publish): has a busybox shell, which CI runners need.
FROM gcr.io/distroless/static-debian12:debug-nonroot AS cli
COPY --from=build /out/agentctl /usr/local/bin/
ENTRYPOINT []

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/agentd /out/agentctl /usr/local/bin/
# Example packages: the quick start applies the reference builder from here.
COPY examples /examples
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/agentd"]
CMD ["serve"]
