# Runner of package scripts: the runtime python3 (standard library only) and the runner binary.
# Build from the root of the repository:
#   docker build -f deploy/runner/Dockerfile -t charter-runner .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /charter-runner ./cmd/charter-runner

FROM python:3.12-slim
COPY --from=build /charter-runner /charter-runner
RUN mkdir -p /work && chown 64198:64198 /work
ENV CHARTER_RUNNER_RUNTIMES=python3=/usr/local/bin/python3
USER 64198:64198
ENTRYPOINT ["/charter-runner"]
