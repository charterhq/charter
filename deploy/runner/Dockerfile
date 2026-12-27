# Runner of package scripts: the runtime python3 (standard library and charter_http) and the runner binary.
# Build from the root of the repository:
#   docker build -f deploy/runner/Dockerfile -t charter-runner .
# The build stage runs on the machine that builds, the last stage runs nothing: no emulation for another processor.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN mkdir /work && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags "-s -w -X main.version=${VERSION}" -o /charter-runner ./cmd/charter-runner

FROM python:3.12-slim
COPY --from=build /charter-runner /charter-runner
# charter_http: scripts read endpoints of the installation through the socket of the call
COPY deploy/runner/charter_http.py /usr/local/lib/python3.12/site-packages/charter_http.py
COPY --from=build --chown=64198:64198 /work /work
ENV CHARTER_RUNNER_RUNTIMES=python3=/usr/local/bin/python3
USER 64198:64198
ENTRYPOINT ["/charter-runner"]
