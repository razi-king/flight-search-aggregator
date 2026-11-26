# Shortcuts. Run `make help` to list them.
.PHONY: help run test race bench cover lint docker up load

help:            ## list targets
	@grep -E '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed 's/:.*##/ —/'

run:             ## run the API on :8080 with the in-memory cache
	go run ./cmd/api

test:            ## unit tests
	go test ./...

race:            ## tests with the race detector (catches unsafe concurrent access)
	go test -race -count=1 ./...

bench:           ## benchmarks that prove the Big-O claims
	go test -run x -bench . -benchmem ./internal/search

cover:           ## coverage report in the browser
	go test -coverprofile=cover.out ./... && go tool cover -html=cover.out

lint:            ## static checks
	go vet ./...

docker:          ## build the container image
	docker build -t flight-search-aggregator .

up:              ## API + Redis with Docker Compose
	docker compose up --build

load:            ## load test (needs k6 and a running API)
	k6 run loadtest/k6.js
