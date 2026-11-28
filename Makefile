VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PREFIX  ?= /usr/local

.PHONY: build universal test install uninstall clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o psnap .

universal:
	mkdir -p dist
	GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/psnap-arm64 .
	GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/psnap-amd64 .
	lipo -create -output dist/psnap dist/psnap-arm64 dist/psnap-amd64
	rm dist/psnap-arm64 dist/psnap-amd64
	tar -C dist -czf dist/psnap-darwin-universal.tar.gz psnap

test:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test -race ./...

install: build
	install -d $(PREFIX)/bin
	install -m 755 psnap $(PREFIX)/bin/psnap

uninstall:
	rm -f $(PREFIX)/bin/psnap

clean:
	rm -rf psnap dist
