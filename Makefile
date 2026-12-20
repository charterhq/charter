.PHONY: build test test-runner test-attacks lint db web web-dev

build:
	go build -o bin/ ./cmd/...

# CHARTER_TENANT_STRICT=1: a query of the core without the organization of its work fails (spec 022)
test:
	CHARTER_TENANT_STRICT=1 go test -race -count=1 ./...

# Sandbox of the script runner: the test binary runs as pid 1 in a container with the flags of the
# compose profile (contracts of spec 014). RUNNER_ARCH defaults to the arch of the host docker.
RUNNER_ARCH ?= $(shell go env GOARCH)
test-runner:
	GOOS=linux GOARCH=$(RUNNER_ARCH) CGO_ENABLED=0 go test -c -o bin/runner.test ./internal/runner
	GOOS=linux GOARCH=$(RUNNER_ARCH) CGO_ENABLED=0 go test -c -o bin/runnerproto.test ./internal/runnerproto
	docker run --rm --platform linux/$(RUNNER_ARCH) \
		--user 64198:64198 --read-only --cap-drop ALL --security-opt no-new-privileges \
		--tmpfs /work:size=64m,mode=0700,uid=64198,gid=64198 --tmpfs /dev/shm:size=16m --tmpfs /tmp:ro,size=4k \
		--pids-limit 128 --memory 1280m --cpus 1 --network none \
		-v $(CURDIR)/bin:/t:ro -v $(CURDIR)/deploy/runner:/py:ro python:3.12-slim /t/runner.test -test.v -test.count=1
	docker run --rm --platform linux/$(RUNNER_ARCH) -v $(CURDIR)/bin:/t:ro python:3.12-slim /t/runnerproto.test -test.count=1

# Attacks of a script in the sandbox on the proxy of integrations: the core runs here (needs
# CHARTER_TEST_DATABASE_URL), the runner image in docker; RUNNER_RUNTIME=runsc runs it under gVisor.
test-attacks:
	docker build -q -f deploy/runner/Dockerfile -t charter-runner:attack .
	CHARTER_ATTACK_RUNNER=charter-runner:attack CHARTER_ATTACK_RUNTIME=$(RUNNER_RUNTIME) go test -count=1 -run TestAttacks -v ./internal/scripts

lint:
	gofmt -l . | (! grep .)
	go vet ./...

db:
	docker compose -f deploy/compose/dev.yml up -d --wait

# Web UI: npm run build puts it into internal/webui/dist, the next go build embeds it.
web:
	cd web && npm ci --no-audit --no-fund && npm run build

# UI with hot reload; the API goes to agentd on CHARTER_DEV_API (default http://localhost:8080).
web-dev:
	cd web && npm run dev
