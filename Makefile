# livekit-go-recorder — dev tasks.

BINARY   := recorder
CMD      := ./cmd/recorder
OUT      := ./bin/$(BINARY)
GOFILES  := $(shell find . -name '*.go' -not -path './vendor/*')

.PHONY: all build run test vet fmt fmt-check tidy clean check lint-sh test-deploy check-deploy

all: check build

## build: compile the recorder binary into ./bin
build:
	@mkdir -p bin
	go build -trimpath -o $(OUT) $(CMD)

## run: build and run locally (reads env from the shell / a sourced .env)
run:
	go run $(CMD)

## test: run unit tests (the reorder buffer suite lives here)
test:
	go test ./...

## vet: static analysis
vet:
	go vet ./...

## fmt: format all Go files in place
fmt:
	gofmt -w $(GOFILES)

## fmt-check: fail if any file is not gofmt-clean
fmt-check:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then echo "gofmt needed on:"; echo "$$out"; exit 1; fi

## tidy: sync go.mod / go.sum
tidy:
	go mod tidy

## check: fmt-check + vet + test (the full gate)
check: fmt-check vet test

## clean: remove build artifacts
clean:
	rm -rf bin

## lint-sh: shellcheck all install/deploy shell scripts
lint-sh:
	shellcheck --severity=warning -x install.sh deploy/bootstrap.sh deploy/lib/common.sh \
	  deploy/livekit/install-livekit.sh deploy/livekit/harden-existing.sh \
	  deploy/livekit/tls-bootstrap.sh \
	  deploy/recorder/install-recorder.sh \
	  deploy/test/test_common.sh deploy/test/test_dryrun.sh deploy/test/assert.sh

## test-deploy: run the bash unit + dry-run integration tests
test-deploy:
	bash deploy/test/test_common.sh
	bash deploy/test/test_dryrun.sh

## check-deploy: shell lint + deploy tests (the installer gate)
check-deploy: lint-sh test-deploy
