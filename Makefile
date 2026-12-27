.PHONY: build test test-stub export-brand

build:
	CGO_ENABLED=0 go build -tags with_gvisor -trimpath -o bin/chaka-daemon ./cmd/chaka-daemon

test:
	go test -tags with_gvisor -v ./...

test-stub:
	go test -v ./...

export-brand:
	python3 brand/export_assets.py
