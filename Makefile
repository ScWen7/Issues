.PHONY: web-build build test test-go-short test-web test-full test-race test-hygiene dev-web serve clean

web-build:
	pnpm --dir web build

build: web-build
	go build -o dist/agentplatform ./cmd/agentplatform

test: test-go-short test-web

test-go-short:
	go test -short -count=1 ./...

test-web:
	pnpm --dir web test

test-full:
	go test -count=1 ./...
	pnpm --dir web test

test-race:
	go test -p 1 -count=1 -race -timeout 15m ./...
	pnpm --dir web test

test-hygiene:
	./scripts/check-test-hygiene.sh

dev-web:
	pnpm --dir web dev

serve: build
	./dist/agentplatform serve

clean:
	rm -rf dist web/dist
