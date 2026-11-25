.PHONY: web-build build test dev clean

web-build:
	pnpm --dir web build

build: web-build
	go build -o dist/agentplatform ./cmd/agentplatform

test:
	go test -v ./...

dev-web:
	pnpm --dir web dev

serve: build
	./dist/agentplatform serve

clean:
	rm -rf dist web/dist
