.PHONY: build test vet fmt run run-serve docker-up

build:
	go build ./...

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './.go/*' -not -path './MaiBot/*')

run:
	go run ./cmd/icarosu chat --config configs/core.yaml

run-serve:
	go run ./cmd/icarosu serve --config configs/core.yaml

docker-up:
	docker compose up --build
