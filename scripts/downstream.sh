#!/bin/sh
# Builds and tests a product against this copy of metap instead of the release that it pins:
#
#   scripts/downstream.sh <module folder> [build|unit|integration]
#
# Nothing in the product changes. "build" compiles everything, the integration tests too; "unit" (the
# default) also runs the unit tests, and "integration" all tests, which need the services of pkg/testkit.
set -eu
metap=$(cd "$(dirname "$0")/.." && pwd)
cd "$1"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp go.mod go.sum "$tmp/"
go mod edit -replace="github.com/metap-org/metap=$metap" "$tmp/go.mod"
export GOWORK=off GOFLAGS="-mod=mod -modfile=$tmp/go.mod"
go build ./...
go vet -tags integration ./...
case "${2:-unit}" in
  build) ;;
  unit) go test ./... ;;
  integration) go test -tags integration ./... ;;
  *) echo "unknown level: $2" >&2; exit 2 ;;
esac
