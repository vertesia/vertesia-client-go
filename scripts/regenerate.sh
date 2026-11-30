#!/usr/bin/env bash
set -euo pipefail

# The generator release is pinned in generator/Dockerfile, which Dependabot keeps current.
generator_image="$(sed -n 's/^FROM //p' generator/Dockerfile)"

docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/local" -w /local "$generator_image" \
    generate -c openapi-generator-config.yaml
bash scripts/patch-openapi-permissive-decode.sh openapi
gofmt -w openapi/*.go
go vet ./...
go test ./...
