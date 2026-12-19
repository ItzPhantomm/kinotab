APP := kinotab
VERSION := 0.1.0
LDFLAGS := -s -w -X github.com/kinotab/kinotab/core/config.Version=$(VERSION)
DIST := dist

.PHONY: all build build-all test test-integration vet clean install

all: build

build:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/$(APP) ./cmd/kinotab

build-all:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/$(APP)-linux-arm64 ./cmd/kinotab
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/$(APP)-linux-amd64 ./cmd/kinotab
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/$(APP)-darwin-arm64 ./cmd/kinotab
	CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/$(APP)-android-arm64 ./cmd/kinotab
	@cd $(DIST) && sha256sum $(APP)-linux-arm64 $(APP)-linux-amd64 $(APP)-darwin-arm64 $(APP)-android-arm64 > SHA256SUMS.txt

vet:
	go vet ./...

test:
	go test -race -count=1 ./tests/unit/...

test-integration:
	go test -v -tags=integration -count=1 ./tests/integration/...

clean:
	rm -rf $(DIST)
	./$(DIST)/$(APP) clean --all 2>/dev/null || true

install: build
	install -m 0755 $(DIST)/$(APP) /usr/local/bin/$(APP) 2>/dev/null || install -m 0755 $(DIST)/$(APP) "$$HOME/.local/bin/$(APP)"
