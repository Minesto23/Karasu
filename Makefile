BINARY      := karasu
VERSION     ?= 1.0.0
INSTALL_DIR ?= $(HOME)/.local/bin
LDFLAGS     := -s -w -X main.version=$(VERSION)

.PHONY: all build build-arm64 test race cover vet fmt check install-bin install clean

all: build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/karasu

build-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY)-arm64 ./cmd/karasu

test:
	go test ./...

race:
	go test -race -count=1 ./...

cover:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

vet:
	go vet ./...

fmt:
	gofmt -s -w .

check: vet race
	@test -z "$$(gofmt -l .)" || (echo "Run 'make fmt' to format files:" && gofmt -l . && exit 1)

install-bin: build
	install -Dm755 $(BINARY) $(INSTALL_DIR)/$(BINARY)

install: install-bin
	$(INSTALL_DIR)/$(BINARY) install

clean:
	rm -f $(BINARY) $(BINARY)-arm64 coverage.out coverage.html
