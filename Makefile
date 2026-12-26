.PHONY: build test vet fmt run run-onebot docker-up

build:
	go build ./...

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './.go/*' -not -path './MaiBot/*')

run:
	go run ./cmd/icarosu -config configs/config.yaml

run-onebot:
	go run ./cmd/icarosu -config configs/config.yaml -onebot

docker-up:
	docker compose up --build
