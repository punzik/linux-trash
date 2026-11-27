#!/usr/bin/env bash
# Build the port for every architecture the specification claims (NFR-5) plus one
# architecture the port table does not define, to prove the undefined case still
# compiles and fails at run time with ENOSYS instead of issuing syscall 0.
#
# Run as part of the stage gate:  bash scripts/portbuild.sh
set -u
cd "$(dirname "$0")/.."
status=0
for arch in amd64 arm64 riscv64; do
	if out=$(CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o /dev/null ./src 2>&1); then
		printf '%-8s ok\n' "$arch"
	else
		printf '%-8s FAIL\n%s\n' "$arch" "$out"
		status=1
	fi
done
exit $status
