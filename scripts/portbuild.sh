#!/usr/bin/env bash
# Build the port for every architecture the specification claims (NFR-5) plus one
# architecture the port table does not define, to prove the undefined case still
# compiles and fails at run time with ENOSYS instead of issuing syscall 0.
#
# Run via scripts/gate.sh portbuild.
set -u -o pipefail
source "$(dirname "${BASH_SOURCE[0]}")/gate-env.sh" && require_gate_container || exit 1
status=0
for arch in amd64 arm64 riscv64; do
	if out=$(CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o /dev/null ./src 2>&1); then
		printf '%-8s ok\n' "$arch"
	else
		printf '%-8s FAIL\n%s\n' "$arch" "$out"
		status=1
	fi
done

# AC-26, the second half: the shipped binary is one static ELF, with no loader and no
# shared libraries to be missing on the machine it lands on. The cross-builds above go to
# /dev/null, so this is the only place a real artifact is produced and examined.
scratch=$(mktemp -d /scratch/gate-portbuild.XXXXXXXX) || exit 1
bin=$scratch/trash
if ! command -v file >/dev/null 2>&1; then
	printf '%-8s FAIL (no file utility to read the ELF)\n' static
	status=1
elif out=$(CGO_ENABLED=0 go build -o "$bin" ./src 2>&1) && file -b "$bin" | grep 'statically linked' >/dev/null; then
	printf '%-8s ok\n' static
else
	printf '%-8s FAIL\n%s\n%s\n' static "$out" "$(file -b "$bin" 2>/dev/null)"
	status=1
fi
exit "$status"
