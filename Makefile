GO ?= /home/ingo/.local/bin/go
NPM ?= /home/ingo/.local/bin/npm
DOCKER ?= docker
ISCC ?= iscc
PATH_WITH_LOCAL := /home/ingo/.local/bin:$(PATH)
IMAGE_PREFIX ?= ghcr.io/wareskop
IMAGE_TAG ?= latest
PLATFORMS ?= linux/amd64,linux/arm64
VERSION ?= $(shell cat VERSION)
GO_BUILD_FLAGS := -trimpath -ldflags="-s -w -X pierward/internal/version.Version=$(VERSION)"

.PHONY: build-ui build-hub build-agent build-proxy build build-release build-windows-setup docker-hub docker-agent docker-all test clean

build-ui:
	cd web && PATH="$(PATH_WITH_LOCAL)" $(NPM) run build

build-hub: build-ui
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -o bin/pierward-hub ./cmd/hub

build-agent:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -o bin/pierward-agent ./cmd/agent

build-proxy:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -o bin/pierward-proxy ./cmd/proxy

build: build-hub build-agent build-proxy

build-release: build-ui
	mkdir -p bin/dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-hub-linux-amd64 ./cmd/hub
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-hub-linux-arm64 ./cmd/hub
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-hub-windows-amd64.exe ./cmd/hub
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-agent-linux-amd64 ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-agent-linux-arm64 ./cmd/agent
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-agent-windows-amd64.exe ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-proxy-linux-amd64 ./cmd/proxy
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-proxy-linux-arm64 ./cmd/proxy
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-proxy-windows-amd64.exe ./cmd/proxy
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build $(GO_BUILD_FLAGS) -o bin/dist/pierward-proxy-darwin-arm64 ./cmd/proxy

build-windows-setup: build-release
	$(ISCC) /DAppVersion=$(VERSION) /DAppNumericVersion=$(VERSION) /DBinaryPath=..\..\bin\dist\pierward-hub-windows-amd64.exe /DOutputDir=..\..\bin\dist deploy/windows/pierward-hub.iss
	$(ISCC) /DAppVersion=$(VERSION) /DAppNumericVersion=$(VERSION) /DBinaryPath=..\..\bin\dist\pierward-proxy-windows-amd64.exe /DOutputDir=..\..\bin\dist deploy/windows/pierward-proxy.iss

docker-hub:
	$(DOCKER) buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -f Dockerfile.hub -t $(IMAGE_PREFIX)/pierward-hub:$(IMAGE_TAG) .

docker-agent:
	$(DOCKER) buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -f Dockerfile.agent -t $(IMAGE_PREFIX)/pierward-agent:$(IMAGE_TAG) .

docker-all: docker-hub docker-agent

test:
	$(GO) test ./...

clean:
	rm -rf bin web/dist
