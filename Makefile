BINARY := scrolls
.DEFAULT_GOAL := all
ifeq ($(OS),Windows_NT)
	BINARY := scrolls.exe
endif

DIST_DIR := dist
# Only explicit make arguments can turn a local build into a release.
VERSION :=
REVISION :=
LDFLAGS := -s -w
ifneq ($(strip $(VERSION) $(REVISION)),)
ifeq ($(and $(strip $(VERSION)),$(strip $(REVISION))),)
$(error Set VERSION and REVISION together for a release)
endif
LDFLAGS += -X main.version=$(VERSION) -X main.revision=$(REVISION)
.PHONY: check-release-key
go-build build-windows-amd64 build-linux-amd64 build-darwin-arm64: check-release-key
check-release-key:
	go run ./cmd/releasecheck --check-key "$(VERSION)"
endif
GO_BUILD := go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)"

.PHONY: all build web-install web-build go-build \
	build-all build-windows-amd64 build-linux-amd64 build-darwin-arm64 \
	test test-race test-e2e test-migration test-config clean

all: build

web-install:
	npm --prefix web ci

web-build:
	npm --prefix web run build

go-build:
	CGO_ENABLED=0 $(GO_BUILD) -o $(BINARY) ./cmd/scrolls

build: web-build go-build

build-windows-amd64:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO_BUILD) -o $(DIST_DIR)/scrolls-windows-amd64.exe ./cmd/scrolls

build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_BUILD) -o $(DIST_DIR)/scrolls-linux-amd64 ./cmd/scrolls

build-darwin-arm64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO_BUILD) -o $(DIST_DIR)/scrolls-darwin-arm64 ./cmd/scrolls

build-all: web-build build-windows-amd64 build-linux-amd64 build-darwin-arm64

test:
	go test -v ./...

test-race:
	go test -race ./...

test-e2e:
	go test -v -race ./e2e/...

test-migration:
	go test ./e2e -count=1 -v -timeout=15m -run "^(TestMCPContract|TestAcceptance(Migration|M0[1-46]))$$"

test-config:
	go test -v ./internal/config/...

clean:
	rm -rf $(BINARY) $(DIST_DIR) web/dist
