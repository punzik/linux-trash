#!/usr/bin/env bash
#
# gate.sh — run the stage gate inside the trash-gate container, never on a host filesystem.
#
# Why: an agent ran `rm --no-preserve-root` against the developer's machine and deleted a
# home directory. The gate is the part of this project that runs the built binary against real
# directories, runs a mutation matrix that rewrites Go files, and mounts filesystems. All of
# that now happens inside a container whose only connection to the host is the repository,
# mounted read-only, so the worst a runaway command can reach is the container. This
# supplements the sandbox rule in AGENTS.md, it does not replace it: the rule that a
# destructive command's target must be a literal path inside a scratch directory still applies
# to everything running here.
#
# Invariants, and the reason each exists:
#
#   * The only host *path* mounted anywhere is this repository, read-only, at /src. Everything
#     else the container writes to is a volume or a tmpfs that belongs to docker. No argument
#     adds a mount, and the two named volumes are mounted with `--mount type=volume` so that a
#     value that happens to look like a path is rejected by docker instead of silently becoming
#     a read-write bind of it — without that, TRASH_GATE_NP_VOLUME=/home/np would have been the
#     second accident, since the container's uid 1000 is the host user's uid.
#   * --rm, no restart policy, no --privileged, no host network.
#   * The gate's hygiene check runs at the end of every gate step and of every non-interactive
#     run, in the same container that did the work. Roots like /tmp and /dev/shm belong to one
#     container, so a check in a later container cannot see what an earlier one left: it would
#     print "clean" forever. An interactive `shell` has no end at which to check.
#   * --security-opt seccomp=unconfined is required, not lazy: the default profile answers
#     EPERM to unshare(2), and without a mount namespace the real-mount tests (AC-11) skip. No
#     capability is granted, and the tests use an unprivileged user namespace.
#   * A step is green only if every check inside it was green. A summary that says "ok" because
#     the last command in the step succeeded is worse than no summary — gofmt -l exits 0 while
#     naming files, so the status of each check is collected, not assumed.
#
# This file runs on both sides. On the host it dispatches; inside the container it is
# re-invoked as `_inside <step>` from the read-only /src, with the working directory already
# the copy. One file, so the host cannot claim a step that the container does not have.
#
# usage (host): scripts/gate.sh <command> [args]
#   build              docker build the gate image (TRASH_GATE_IMAGE to override the tag)
#   gate               the whole gate of docs/handoff.md §4, one summary at the end
#   suite              gofmt, vet, build, go test -count=1
#   test2              go test -count=2 and -count=2 -shuffle=on
#   race               CC=clang go test -race -count=1
#   corpus             go test -run TestAC3ParityCorpus -v -count=1
#   retry              the collision-window test alone, PASS or SKIP with its reason
#   baseline           re-record into /scratch/golden, report drift, touch no golden file
#   portbuild          scripts/portbuild.sh
#   docrefs            scripts/docrefs.py
#   dupecomments       scripts/dupecomments.sh (a comment paragraph pasted twice)
#   nfr9               the 500-line limit of NFR-9
#   hygiene            the shared-root check (also appended to every other command)
#   mutants [names...] scripts/mutants.py
#   ac15               AC-15: a million-file tree moved by one rename, counted under strace
#   disk               measure fsync where AC-18 looks for it
#   shell              interactive shell in the copied tree (no hygiene check: it has no end)
#   run CMD            any other command, with the tree copied first
#
# Environment: only TRASH_GATE_IMAGE, TRASH_GATE_SCRATCH_VOLUME and TRASH_GATE_NP_VOLUME, and
# the last two take docker *volume names*, not paths (validated below).
#
# usage (inside the container, called by the host side): scripts/gate.sh _inside <step> [args]
set -u

IMAGE=${TRASH_GATE_IMAGE:-trash-gate:dev}
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# ---------------------------------------------------------------------------------------
# host side
# ---------------------------------------------------------------------------------------

# Scratch and the dataset root are volumes, not directories of the container's overlay. That
# is not tidiness. Several tests put their test basket at the root of the filesystem holding
# the operand — on a developer machine that means inside /tmp, because /tmp is a mount point
# there — and with the operand inside the overlay the root of that filesystem is /, so such a
# test asks permission to write at / and fails for a reason that has nothing to do with the
# code. Mounting /dev/shm as a real tmpfs is exactly why that case passed while /tmp and
# /srv/np failed. A volume is also an ordinary filesystem, which is what the corpus requires
# (FR-22), where a tmpfs at /scratch would not be.
#
#   /tmp      a tmpfs, because /tmp is a tmpfs on a developer machine: the same mountinfo
#             answer, the same filesystem root
#   /scratch  TMPDIR, an ordinary filesystem on a real disk
#   /srv/np   the root the AC names. As a volume it is disk-backed, and the collision window
#             of AC-18 needs that: measured here, about 5 ms per fsync against about a
#             microsecond on tmpfs. The retry branch is observed rather than skipped, and M12
#             has something to be caught by.
SCRATCH_VOL=${TRASH_GATE_SCRATCH_VOLUME:-trashgate-scratch}
NP_VOL=${TRASH_GATE_NP_VOLUME:-trashgate-np}

# A docker volume name, and only that. `-v NAME:/dst` would take a path just as happily, and a
# path becomes a read-write bind of a host directory — with the container's uid 1000 equal to
# the host user's, that is the whole home directory, writable, inside the "hermetic" gate. The
# name is validated here and the mount below says type=volume, so both halves refuse a path.
check_volume_name() {
	local name=$1
	if [[ ! "$name" =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ ]]; then
		echo "gate: $2 must be a docker volume name (letters, digits, . _ -), got: $name" >&2
		echo "gate: a host path is never mounted; this is the rule, not a limitation" >&2
		exit 1
	fi
}

# A volume docker creates inherits the ownership of the directory it replaces; the volumes are
# created once and never re-created, since the suite is not root and must be able to write.
ensure_volume() {
	local vol=$1
	if ! docker volume inspect "$vol" >/dev/null 2>&1; then
		docker volume create "$vol" >/dev/null || {
			echo "gate: cannot create the volume $vol" >&2
			exit 1
		}
	fi
}

docker_check() {
	if ! docker info >/dev/null 2>&1; then
		echo "gate: the docker daemon is not reachable; the gate does not fall back to the host" >&2
		exit 1
	fi
	if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
		echo "gate: image $IMAGE does not exist; run: scripts/gate.sh build" >&2
		exit 1
	fi
	check_volume_name "$SCRATCH_VOL" TRASH_GATE_SCRATCH_VOLUME
	check_volume_name "$NP_VOL" TRASH_GATE_NP_VOLUME
	ensure_volume "$SCRATCH_VOL"
	ensure_volume "$NP_VOL"
}

# The copy step every container run begins with. tar rather than cp -a: as an unprivileged
# user cp -a fails to preserve ownership, and that noise hides the errors worth reading.
COPY='rm -rf /work/trash && mkdir -p /work/trash && tar -C /src --exclude=./trash -cf - . | tar -C /work/trash -xf - && cd /work/trash'

# Runs body inside the container after the tree has been copied. The named steps go through the
# `_inside` dispatch of this same file, so the host cannot claim a step the container does not
# implement; `run` passes a command straight through.
#
# The hygiene check is appended to the same container on purpose: /tmp, /dev/shm and /work are
# this container's own, and a check running in the next container would report a clean state
# that this one never had. The body's own status is kept — a step that fails while leaving
# nothing behind is still a failing step.
# The part of the container script that must reach the container literally: `$GATE_BODY`, `$?`
# and `$status` belong to the container's shell, not to this one. Written as a quoted heredoc so
# the host never expands them and nobody has to count backslashes.
INNER=$(cat <<'EOS'
status=0
bash -o errexit -o pipefail -c "$GATE_BODY" || status=$?
if ! bash /src/scripts/gate.sh _inside hygiene; then
	status=1
fi
exit $status
EOS
)

run_container() {
	local body=$1
	# The copy step keeps errexit — a tree that did not arrive must stop the run. The body runs
	# under its own `bash -o errexit`, so `cmd1; cmd2` stops at cmd1 and the status of that shell
	# is the body's status; then the hygiene check runs whatever happened, because a step that
	# failed while leaving nothing behind is still a failing step. The body travels in an
	# environment variable, so nothing here has to re-quote whatever the caller wrote.
	docker run --rm --security-opt seccomp=unconfined \
		-v "$repo":/src:ro \
		--tmpfs /tmp \
		--mount "type=volume,src=$SCRATCH_VOL,dst=/scratch" \
		--mount "type=volume,src=$NP_VOL,dst=/srv/np" \
		-e GATE_BODY="$body" \
		"$IMAGE" bash -o errexit -o pipefail -c \
		"$COPY
$INNER"
}

run_step() { run_container "bash /src/scripts/gate.sh _inside $*"; }

# ---------------------------------------------------------------------------------------
# container side
# ---------------------------------------------------------------------------------------

_inside_step() {
	local step=${1:-}
	[ $# -gt 0 ] && shift
	case $step in
		suite) _this_suite ;;
		test2) _this_test2 ;;
		race) CC=clang go test -race -count=1 ./src/ ;;
		corpus) go test ./src/ -run TestAC3ParityCorpus -v -count=1 ;;
		retry) go test ./src/ -run TestCollisionRetryTakesTheNextSuffix -count=1 -v ;;
		baseline) _this_baseline ;;
		portbuild) bash scripts/portbuild.sh ;;
		docrefs) python3 scripts/docrefs.py ;;
		dupecomments) bash scripts/dupecomments.sh ;;
		ac15) _this_ac15 ;;
		nfr9) _this_nfr9 ;;
		hygiene) _this_hygiene ;;
		mutants) python3 scripts/mutants.py "$@" ;;
		disk) _this_disk "$@" ;;
		 *)
			echo "_inside: unknown step '$step'" >&2
			return 2
			;;
	esac
}

# One check, its own verdict: a step that printed a failed check and then said "ok" is the
# thing that makes a green gate lie. `gofmt -l src` exits 0 while naming files, so emptiness is
# tested by _gofmt_empty rather than by the exit code, and each step collects the statuses of
# its checks instead of reporting the status of whatever it ran last.
_check() {
	local name=$1
	shift
	echo "== $name =="
	if "$@"; then
		echo "-- $name: ok"
	else
		echo "-- $name: FAILED" >&2
		return 1
	fi
}

_gofmt_empty() {
	local out
	out=$(gofmt -l src)
	if [ -n "$out" ]; then
		printf 'unformatted files:\n%s\n' "$out" >&2
		return 1
	fi
}

_this_suite() {
	local st=0
	_check "gofmt -l src (must be empty)" _gofmt_empty || st=1
	_check "go vet ./src" go vet ./src || st=1
	_check "go build -o trash ./src" go build -o trash ./src || st=1
	_check "go test ./src/ -count=1" go test ./src/ -count=1 || st=1
	return $st
}

_this_test2() {
	local st=0
	_check "go test ./src/ -count=2" go test ./src/ -count=2 || st=1
	_check "go test ./src/ -count=2 -shuffle=on" go test ./src/ -count=2 -shuffle=on || st=1
	return $st
}

# The corpus is re-recorded into a scratch directory and compared, never over the golden
# files: the gate must report what the container's rm says without touching the ground truth
# AC-3 is measured against. The recorded corpus came from rm 9.11 and this image has its own
# rm, so drift is reported as a number, not silently, and not turned into a failure either.
#
# The output directory is a literal, not a variable: AGENTS forbids a destructive command
# whose target is a variable, and `rm -rf` on something an environment variable chose is
# exactly that, even when the worst blast radius is one container.
_this_baseline() {
	local out=/scratch/golden
	rm -rf /scratch/golden
	bash scripts/baseline.sh "$out" || return 1
	printf '\nrm in this container: %s\n' "$("${TRASH_RM:-rm}" --version | head -1)"
	# The comparison has to be smarter than diff. A golden file records the version of the rm
	# that produced it twice: as a field of its own, and inside the bytes it printed for
	# --version. A raw diff calls every case different; a diff that ignores the version field
	# still calls the five --version/--help cases different. What the gate needs is whether
	# this rm *behaves* the way the recorded corpus says — so the exit code and the
	# filesystem state are compared as they are, and only the program's own help/version
	# banner is folded, and only for the cases that asked for it.
	python3 - testdata/rm-baseline "$out" <<'PY' || exit 1
import base64
import json
import pathlib
import sys

recorded, other = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])


def load(path):
    return json.loads(path.read_text())


versions = set()
for base in (recorded, other):
    for f in base.glob("*.json"):
        version = load(f).get("program_version", "")
        if version:
            versions.add(version)
            versions.add(version.rsplit(")", 1)[-1].strip())


def fold(value):
    for v in versions:
        value = value.replace(v, "<VERSION>")
    return value


cases = sorted(recorded.glob("*.json"))
missing, banner, drift = [], [], []
for f in cases:
    g = other / f.name
    if not g.exists():
        missing.append(f.name)
        continue
    a, b = load(f), load(g)
    argv = base64.b64decode(a["args_b64"]).split(b"\0")
    asked = any(x in (b"--help", b"--version") for x in argv)
    for key in a:
        if key == "program_version":
            continue
        x, y = a[key], b.get(key)
        if isinstance(x, str) and key.endswith("_b64"):
            x = base64.b64decode(x).decode("utf-8", "replace")
            y = base64.b64decode(y).decode("utf-8", "replace") if isinstance(y, str) else y
            if asked:
                # The reference reciting its own banner is a property of the coreutils build:
                # 9.11 packaged by NixOS wrapped the option list one per line, 9.7 packaged by
                # Debian does not, and the packager line and the copyright year are not
                # behaviour. Fold only this, and only when the case asked for it.
                x, y = fold(x), fold(y)
        if x != y:
            (banner if asked and key in ("stdout_b64", "stderr_b64") else drift).append(
                (f.name, key, x, y))

print(f"cases compared: {len(cases)}")
if missing:
    print("missing in this run:", ", ".join(missing))
    print("  a case the container did not record is a difference, not a gap in the report")
if banner:
    print(f"the reference's own --help/--version text differs in "
          f"{len({n for n, *_ in banner})} case(s): "
          + ", ".join(sorted({n for n, *_ in banner})))
    print("  a different coreutils build, with a different packager and a different option "
          "list; the parity test compares against the recorded corpus regardless")
if drift or missing:
    print(f"behavioural drift: {len({n for n, *_ in drift})} field difference(s), "
          f"missing: {len(missing)}")
    for name, key, x, y in drift[:8]:
        print(f"  {name} field {key}\n    recorded: {x!r}\n    this run: {y!r}")
    sys.exit(1)
print("behavioural drift: none — outside its own help/version text this container's rm "
      "agrees with the recorded corpus")
PY
	[ -z "$(git status --porcelain -- testdata 2>/dev/null)" ] || {
		echo "baseline: the golden directory was modified; it must not be" >&2
		git status --porcelain -- testdata >&2
		return 1
	}
}

_this_nfr9() {
	# NFR-9: no file over 500 lines. The listing is printed too, so the number in a report can
	# be read off the same run that made the verdict.
	find src -name '*.go' -exec wc -l {} + | sort -n | tail -3
	local bad
	bad=$(find src -name '*.go' -exec wc -l {} + | awk '$1 > 500 && $2 != "total" {print}')
	if [ -n "$bad" ]; then
		printf 'over the 500-line limit of NFR-9:\n%s\n' "$bad" >&2
		return 1
	fi
	echo "no file over 500 lines"
}

# The shared-root check of the gate, against the container's roots, and it runs at the end of
# every container run (see run_container). /scratch is the first name on the list because
# TMPDIR lives there: on a developer machine the scratch is /tmp, which is why the leftover
# `/tmp/.trash` of 2e was visible at all, and a check that kept looking at /tmp inside a
# container where /tmp is a fresh tmpfs would be a check that cannot fail.
_this_hygiene() {
	local found
	found=$(for d in /scratch / /tmp /dev/shm /srv/np /var/tmp /work; do
		ls -A "$d" 2>/dev/null | sed "s|^|$d/|"
	done | grep -e '/trash-ac' -e '/gate-fsync-probe$' -e '/\.trash$')
	if [ -n "$found" ]; then
		printf 'left behind at a root of this container:\n%s\n' "$found" >&2
		return 1
	fi
	echo "nothing left at /scratch, /, /tmp, /dev/shm, /srv/np, /var/tmp, /work"
}

_this_ac15() {
	# AC-15 is the one step that is a measurement instead of an assertion, and two of
	# its conditions cannot be left to the default environment. The file count is the
	# number AC-15 names, so it is passed in: without it the test skips, and a skip here
	# is a step that did not happen, which is why the verdict is read from the log line
	# the test prints when it really measured something.
	#
	# The fixture also has to stand on a real disk. The image keeps TMPDIR on the scratch
	# volume, but this step names its own directory under /scratch anyway: the default
	# would work, and a step that depends on an image default stops working the day the
	# default changes. What must not happen is a fixture on a tmpfs, where the journal's
	# fsync costs microseconds and a wall time says nothing about the machine the promise
	# is made to — /scratch is ext4 on the same disk as the host root, the same
	# substitution docs/docker-gate.md section 2 describes for /srv/np.
	local out rc
	mkdir -p /scratch/trash-ac15
	out=$(mktemp)
	if TMPDIR=/scratch/trash-ac15 TRASH_AC15_FILES=1000000 \
		go test ./src/ -count=1 -timeout 25m \
		-run '^TestAC15WholeTreeMoveHasConstantCost$' -v >"$out" 2>&1; then
		rc=0
	else
		rc=1
	fi
	sed -n 's/^ *ac15_test\.go:[0-9]*: //p' "$out" |
		grep -E '^(AC-15|fixture wide|basket)' || true
	if grep -q '^--- SKIP' "$out"; then
		echo "AC-15 skipped, so the measurement did not happen:"
		grep -A1 '^--- SKIP' "$out" | sed 's/^/  /'
		rc=1
	fi
	if [ "$rc" = 0 ] && ! grep -q 'AC-15: 1000000 files moved' "$out"; then
		echo "AC-15 reported success without reporting what it measured"
		rc=1
	fi
	[ "$rc" = 0 ] || sed -n '1,40p' "$out"
	rm -f "$out"
	# Left to itself this directory would be caught by hygiene, whose first pattern is
	# `trash-ac*` one level under /scratch. It is removed here, by the same literal path
	# it was created at, so a step that passed leaves nothing behind.
	rm -rf /scratch/trash-ac15
	return "$rc"
}

_this_disk() {
	python3 - "${1:-/srv/np}" <<'PY' || exit 1
import os, shutil, sys, time
root = sys.argv[1]
if not os.path.isdir(root):
    print(f"{root}: not present; the collision window has no filesystem to be observed on")
    sys.exit(1)
d = os.path.join(root, "gate-fsync-probe")
try:
    os.makedirs(d, exist_ok=True)
    samples = []
    path = os.path.join(d, "probe")
    for _ in range(5):
        with open(path, "wb") as f:
            f.write(b"probe" * 200)
            start = time.time()
            f.flush()
            os.fsync(f.fileno())
            samples.append((time.time() - start) * 1e6)
        os.remove(path)
finally:
    # The probe directory is the subject's own dirt: leaving it in /srv/np would be the sort
    # of residue the hygiene line exists to catch.
    shutil.rmtree(d, ignore_errors=True)
samples.sort()
median = samples[len(samples) // 2]
print(f"{root}: median fsync {median:.0f} us; TestCollisionRetryTakesTheNextSuffix needs >= 200 us")
PY
}

# ---------------------------------------------------------------------------------------
# dispatch
# ---------------------------------------------------------------------------------------

if [ "${1:-}" = "_inside" ]; then
	shift
	_inside_step "$@"
	exit $?
fi

case ${1:-} in
	build)
		docker build -t "$IMAGE" "$repo"
		;;
	gate)
		docker_check
		status=0
		# The matrix is deliberately not in this list: it is its own long run, and the summary
		# says so rather than leaving it out silently. `scripts/gate.sh mutants` runs it.
		for step in suite test2 corpus retry race baseline portbuild docrefs dupecomments nfr9 ac15; do
			printf '\n\033[1m==== %s ====\033[0m\n' "$step"
			start=$(date +%s)
			if run_step "$step"; then
				printf '%s\n' "---- ${step}: ok ($(( $(date +%s) - start ))s)"
			else
				printf '%s\n' "---- ${step}: FAILED ($(( $(date +%s) - start ))s)"
				status=1
			fi
		done
		# Not a green step: a skip here means the retry branch was not observed, and the line
		# has to be read, not summarised away. `go test` exits 0 on a skip, so the word
		# "ok" would be a lie about what happened.
		printf '\n\033[1m==== disk (the AC-18 filesystem) ====\033[0m\n'
		run_step disk || status=1
		printf '\n\033[1m==== gate summary ====\033[0m\n'
		if [ "$status" = 0 ]; then
			echo "every step passed. read the retry line: PASS means the collision window was"
			echo "observed, SKIP means the retry branch is untested on this filesystem. the"
			echo "mutation matrix is a separate run: scripts/gate.sh mutants"
		else
			echo "at least one step failed; the numbers above are from the container, not the host"
		fi
		exit $status
		;;
	shell)
		docker_check
		docker run --rm -it --security-opt seccomp=unconfined \
			-v "$repo":/src:ro \
			--tmpfs /tmp \
			--mount "type=volume,src=$SCRATCH_VOL,dst=/scratch" \
			--mount "type=volume,src=$NP_VOL,dst=/srv/np" \
			"$IMAGE" bash -c "$COPY
exec /bin/bash"
		;;
	run)
		shift
		docker_check
		run_container "$*"
		;;
	*)
		for known in suite test2 race corpus retry baseline portbuild docrefs dupecomments nfr9 ac15 hygiene \
			mutants disk; do
			if [ "${1:-}" = "$known" ]; then
				docker_check
				run_step "$@"
				exit $?
			fi
		done
		sed -n '/^# usage (host):/,/^# usage (inside)/p' "${BASH_SOURCE[0]}" |
			sed 's/^# \{0,1\}//; $d'
		exit 2
		;;
esac
