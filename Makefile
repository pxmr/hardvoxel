VERSION ?= 0.1.0
GO ?= go
LDFLAGS := -s -w -X github.com/pxmr/hardvoxel/internal/version.Version=$(VERSION)

.PHONY: build test vet formal e2e sandbox registry ssh-admin vm release clean

build:
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/hardvoxel ./cmd/hardvoxel
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/hardvoxel-daemon ./cmd/hardvoxel-daemon

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

formal:
	./formal/check.sh

e2e: build
	HARDVOXEL_CLI=$(CURDIR)/dist/hardvoxel \
	HARDVOXEL_DAEMON=$(CURDIR)/dist/hardvoxel-daemon \
	test/e2e.sh

sandbox: build
	test/sandbox/run.sh --check

registry: build
	HARDVOXEL_CLI=$(CURDIR)/dist/hardvoxel \
	HARDVOXEL_DAEMON=$(CURDIR)/dist/hardvoxel-daemon \
	test/registry.sh

ssh-admin: build
	HARDVOXEL_CLI=$(CURDIR)/dist/hardvoxel \
	HARDVOXEL_DAEMON=$(CURDIR)/dist/hardvoxel-daemon \
	test/ssh-admin.sh

vm: build
	HARDVOXEL_CLI=$(CURDIR)/dist/hardvoxel \
	HARDVOXEL_DAEMON=$(CURDIR)/dist/hardvoxel-daemon \
	test/vm/run.sh

release:
	rm -rf dist/release
	mkdir -p dist/release
	for arch in amd64 arm64; do \
		stage="dist/release/stage-$$arch"; \
		mkdir -p "$$stage"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$$stage/hardvoxel" ./cmd/hardvoxel; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$$stage/hardvoxel-daemon" ./cmd/hardvoxel-daemon; \
		cp -a deploy "$$stage/deploy"; \
		tar -czf "dist/release/hardvoxel_$(VERSION)_linux_$$arch.tar.gz" -C "$$stage" .; \
		sha256sum "dist/release/hardvoxel_$(VERSION)_linux_$$arch.tar.gz" > "dist/release/hardvoxel_$(VERSION)_linux_$$arch.tar.gz.sha256"; \
		rm -rf "$$stage"; \
	done

clean:
	rm -rf dist
