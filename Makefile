GO ?= go

.PHONY: build

build:
	$(GO) build -o bin/charmd ./cmd/charmd
