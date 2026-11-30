BINARY := aglog
PREFIX  ?= /usr/local/bin

build:
	go build -o $(BINARY) .

test:
	go test ./... -v

vet:
	go vet ./...

install: build
	install -m 0755 $(BINARY) $(PREFIX)/$(BINARY)

.PHONY: build test vet install
