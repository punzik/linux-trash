# trash-gate — the hermetic test environment for this repository.
#
# This is NOT a way to build the program: `trash` is `go build -o trash ./src` (see README).
# The image holds the toolchain and the scratch layout the gate runs in; the repository itself
# is not copied into it. It lives under scripts/, next to the gate's single entry point
# (scripts/gate.sh), and not at the repository root, where a Dockerfile reads as "build the
# project in a container" — `docker build .` at the root is expected to fail.
#
# Why this exists: one agent ran `rm --no-preserve-root` against the developer's machine
# and deleted a home directory. Since then, the gate is not allowed to run on a host
# filesystem at all. Everything in the gate list — builds, the test suite, the corpus,
# the mutation matrix — runs inside this image, where the only thing a runaway command can
# reach is the container. The only host *path* mounted in here is the repository, read-only at
# /src (scripts/gate.sh); every run copies it to /work/trash before working, so no command in a
# gate can write to the tree on the host. The writable mounts are one tmpfs and two docker
# volumes — there is no writable host path in the mount table, and gate.sh rejects a volume
# name that looks like a path, so a read-write bind cannot be configured by accident.
#
# Build:   scripts/gate.sh build
# Use:     scripts/gate.sh gate | suite | mutants | corpus | shell
#
# The image is amd64-only on purpose. NFR-5 portability is proven by cross-compiling inside
# this image (scripts/portbuild.sh builds arm64 and riscv64), not by running the gate on
# those architectures; supporting a second gate architecture would mean a second Go
# checksum and a second set of timings for every number in the reports.
# Pinned by digest, not by tag: `trixie-slim` moves under the build, and a moved base image
# silently changes the version of `rm` whose behaviour the corpus was recorded from. The tag is
# written where a human can see what the digest stands for: debian:trixie-slim.
FROM debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ARG TARGETPLATFORM
RUN test "$TARGETPLATFORM" = "linux/amd64" || { \
      echo "this image is built for linux/amd64; cross-architecture builds are done inside it" >&2; \
      exit 1; \
    }

# go      — the toolchain. Debian trixie ships golang-go 1.24, go.mod requires go 1.26,
#           so the toolchain comes from the official tarball with a pinned checksum.
# clang   — `go test -race` needs a cgo compiler, and this project has no gcc.
# python3 — scripts/docrefs.py and scripts/mutants.py.
# git     — scripts/docrefs.py resolves citations against history.
# strace  — AC-15 (`strace -c` must show no getdents for the tree).
# util-linux — `unshare` and `mount`: the real-mount tests (AC-11) make a tmpfs and a bind
#           mount inside a private namespace. It also brings `losetup`, and loop devices are
#           still not usable here: /dev/loop* has no namespace, so a loop device made in a
#           container is a device in the host kernel, still registered after the container is
#           gone — and this container has no /dev/loop* nodes and no capabilities, which is
#           what actually closes that route. The slow-fsync filesystem AC-18 needs comes from a
#           docker volume on a real disk instead.
# file    — scripts/portbuild.sh proves the shipped artifact is one static ELF.
# zsh, fish — the completion scripts of FR-59 are shell code; the suite parses them with the
#           shells they are written for, the same way it drives bash.
RUN --mount=type=tmpfs,target=/var/lib/apt/lists \
    apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl \
      clang python3 git strace file zsh fish \
      util-linux

ARG GO_VERSION=1.26.5
ARG GO_SHA256_amd64=5c2c3b16caefa1d968a94c1daca04a7ca301a496d9b086e17ad77bb81393f053
RUN --mount=type=tmpfs,target=/tmp \
    curl -fsSLo /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
    && echo "$GO_SHA256_amd64  /tmp/go.tgz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tgz
ENV PATH=/usr/local/go/bin:$PATH \
    GOTOOLCHAIN=local \
    CGO_ENABLED=1

# The suite runs as an unprivileged user, and this is not a style choice:
# scripts/baseline.sh refuses to run as root (uid 0 prompts and permission errors differ,
# so a root run would rewrite the AC-3 ground truth with wrong expectations), and several
# tests assert the unprivileged form of a refusal.
RUN useradd --uid 1000 --create-home --shell /bin/bash gate
# The image has no /boot. One stage-1 test asserts that /boot is vfat *when it exists*,
# because on the development machine it is, and that is where the §8 warning about a
# filesystem without the sticky bit is checked. A container's /boot is a directory of the
# filesystem under it, and the test would then be checking that a container's /boot is vfat.
# rmdir rather than rm -r: an image that does ship something in /boot fails the build here
# instead of quietly losing the files.
RUN rmdir /boot
# A writable tree for the copy of the repository, and a scratch tree for TMPDIR.
#
# /scratch is not chowned-and-used-as-a-directory: it is a MOUNT POINT for a volume the
# runner creates (scripts/gate.sh). That is not tidiness. Several tests put their test basket
# at the root of the filesystem holding the operand, which on a developer machine means
# inside /tmp or /var/tmp, because those are mount points. With TMPDIR on the container's
# own overlay filesystem the root of that filesystem is /, and the test then tries to create
# its basket at / — permission denied for an unprivileged user, and a real failure of the
# wrong kind. A volume mounted at /scratch makes the scratch a filesystem root the way the
# host's /tmp is one. It is also an ordinary filesystem, not a tmpfs: the corpus refuses to
# run on a pseudo one (FR-22).
RUN mkdir -p /work /scratch /srv/data /home/gate/.cache/go-build \
	&& chown -R gate:gate /work /scratch /srv/data /home/gate/.cache
ENV TMPDIR=/scratch

WORKDIR /work
USER gate
CMD ["/bin/bash"]
