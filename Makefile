.PHONY: all client client-mac client-linux test clean

all: client

client:
	@echo "==> Building Ethifi Client (Windows amd64)..."
	powershell -ExecutionPolicy Bypass -File scripts/build-windows.ps1

client-mac:
	@echo "==> Building Ethify Client (macOS arm64)..."
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/ethify-client-darwin-arm64 ./cmd/ethify-client

client-linux:
	@echo "==> Building Ethify Client (Linux / Steam Deck amd64)..."
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/ethify-client-linux-amd64 ./cmd/ethify-client

test:
	@echo "==> Running All Unit Tests..."
	go test -v ./...

clean:
	rm -f bin/ethify-client.exe bin/ethify-client-linux-amd64 bin/ethify-client-darwin-arm64
