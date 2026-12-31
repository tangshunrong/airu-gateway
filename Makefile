BINARY ?= airu
VERSION ?= 0.1.1
LDFLAGS ?= -s -w -X github.com/tangshunrong/airu-gateway/internal/util.Version=$(VERSION)

.PHONY: all build test race vet fmt lint run run-example demo mockllm docs-site docker cross clean

all: build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

test:
	go test ./... -count=1

race:
	go test ./... -race -count=1

vet:
	go vet ./...

fmt:
	gofmt -w .

run: build
	./$(BINARY) --config ./configs/minimal.json --data-dir ./data --port 8080

mockllm:
	CGO_ENABLED=0 go build -o $(BINARY)-mockllm ./cmd/mockllm

demo:
	./scripts/demo.sh

docs-site:
	go run ./cmd/docsite -out site

run-example: build
	mkdir -p ./data
	cp configs/airu.example.json ./data/config.json
	./$(BINARY) --config ./data/config.json --data-dir ./data --port 8080

docker:
	docker build -t airu-gateway:$(VERSION) .

cross:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/airu-linux-arm64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/airu-linux-amd64 .
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/airu-windows-amd64.exe .

clean:
	rm -rf dist data $(BINARY) airu.exe
