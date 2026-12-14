default: fmt lint build generate

build:
	go build -v ./...

install: build
	go install -v ./...

lint:
	golangci-lint run

# Formats the examples and generates docs/ from them, the templates and the
# provider's schema, which OpenTofu reports.
generate:
	cd tools; go generate ./...

docs-validate:
	sh tools/docs.sh validate

fmt:
	golangci-lint fmt

# Every test: the client's, and each resource's against a fake router through
# OpenTofu.
test:
	go test -v -cover -timeout 20m ./...

# The same, with TF_ACC set.
testacc:
	TF_ACC=1 go test -v -cover -timeout 20m ./...

.PHONY: default build install lint generate docs-validate fmt test testacc
