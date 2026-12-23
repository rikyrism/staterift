.PHONY: build test lint chart image demo e2e down

build:
	go build -o staterift ./cmd/staterift

test:
	go test -race ./...

lint:
	golangci-lint run

chart:
	helm lint charts/staterift

image:
	docker build -t staterift:dev .

demo:
	KEEP=1 ./scripts/e2e.sh
	@echo "UI: http://localhost:8080"

e2e:
	./scripts/e2e.sh

down:
	docker compose down -v
