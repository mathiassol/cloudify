VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/mathiassol/cloudify/internal/version.Version=$(VERSION)
GO ?= go

.PHONY: build daemon cli web test clean

build: web daemon cli

web:
	cd web && npm ci && npm run build
	rm -rf internal/console/dist && mkdir -p internal/console/dist && cp -r web/dist/* internal/console/dist/ && touch internal/console/dist/.keep

daemon:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -ldflags "$(LDFLAGS)" -o dist/cloudifyd-linux-amd64 ./cmd/cloudifyd
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -ldflags "$(LDFLAGS)" -o dist/cloudifyd-linux-arm64 ./cmd/cloudifyd

cli:
	for os in linux darwin windows; do for arch in amd64 arm64; do \
	  ext=""; [ $$os = windows ] && ext=".exe"; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -ldflags "$(LDFLAGS)" -o dist/cloudify-$$os-$$arch$$ext ./cmd/cloudify; \
	done; done

test:
	$(GO) test ./...

clean:
	rm -rf dist
