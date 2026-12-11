.PHONY: build test e2e vet fmt clean install

BINARY := bin/mergecheck
PKG    := ./cmd/mergecheck

build:
	@mkdir -p bin
	go build -trimpath -o $(BINARY) $(PKG)

test:
	go test ./...

e2e: build
	@./scripts/demo.sh

vet:
	go vet ./...

fmt:
	gofmt -w .

clean:
	rm -rf bin

install:
	go install $(PKG)
