BINARY := forgejo-claude
PACKAGE := ./cmd/forgejo-claude
DIST := dist
BUILD := CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"
STATICCHECK ?= $(shell go env GOPATH)/bin/staticcheck

.PHONY: build release test race vet staticcheck gofmt check integration clean

build:
	$(BUILD) -o $(DIST)/$(BINARY) $(PACKAGE)

release:
	GOOS=linux GOARCH=amd64 $(BUILD) -o $(DIST)/$(BINARY)-linux-amd64 $(PACKAGE)
	GOOS=linux GOARCH=arm64 $(BUILD) -o $(DIST)/$(BINARY)-linux-arm64 $(PACKAGE)

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet -tags integration ./...

staticcheck:
	$(STATICCHECK) -tags integration ./...

gofmt:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "gofmt -l:"; echo "$$unformatted"; exit 1; fi

check: gofmt vet staticcheck test race

integration:
	go test -tags integration -count=1 -timeout 15m -v ./test/integration/...

clean:
	rm -rf $(DIST)
