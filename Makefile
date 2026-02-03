.PHONY: build clean all

VERSION := 1.0.0
LDFLAGS := -ldflags="-s -w -X main.Version=$(VERSION)"

all: build-windows build-darwin build-darwin-arm64 build-linux

build:
	go build $(LDFLAGS) -o queryvia-agent .

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o queryvia-agent-windows.exe .

build-darwin:
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o queryvia-agent-darwin .

build-darwin-arm64:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build $(LDFLAGS) -o queryvia-agent-darwin-arm64 .

build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o queryvia-agent-linux .

clean:
	rm -f queryvia-agent queryvia-agent-windows.exe queryvia-agent-darwin queryvia-agent-darwin-arm64 queryvia-agent-linux

test:
	go test -v ./...

deps:
	go mod download
	go mod verify
