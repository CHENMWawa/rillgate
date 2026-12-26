GO ?= go
export CGO_ENABLED := 0
ARCH ?= amd64
OUT := dist/rillgate-linux-$(ARCH)

.PHONY: build test check
build:
	mkdir -p dist
	GOOS=linux GOARCH=$(ARCH) $(GO) build -trimpath -buildvcs=false -ldflags='-s -w' -o $(OUT) ./cmd/rillgate

test:
	$(GO) test -trimpath ./...

check: test
	$(GO) vet ./...
	$(GO) mod verify
