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
#     a read-write bind of it — without that, TRASH_GATE_DATA_VOLUME=/home/user would have been the
#     second accident, since the container's uid 1000 is the host user's uid.
#   * Scratch and the dataset root are volumes **of one run**: their names carry the run id, and
#     both are removed when the run ends. They used to be two fixed volumes shared by every run,
#     and that made two runs see each other's fixtures — the hygiene check of one reported the
#     leftovers of the other as `left behind`, which happened twice during 3b, and it ruled out
#     running any two steps at once. A host process that is SIGKILLed runs no trap, so the next
#     run reclaims what the dead one left (see gate_reap_orphans): an exited container of ours,
#     a running one whose host pid is gone, and the dangling volumes of both.
#   * The container is started detached and removed by this script after its log has been saved.
#     `--rm` deletes the container's log together with the container, and a full mutation matrix
#     was signed with a log that had five rows in it because the host-side stream of `docker run`
#     stopped delivering — the run had finished, every row was in the daemon's copy (journald),
#     and the file the report cited did not have them. The daemon's log is the artifact now, and
#     the step is red when the artifact does not reach its last line.
#   * --rm is deliberately absent (see the log invariant); everything else holds: no restart
#     policy, no --privileged, no host network, and the container is removed on every exit path —
#     by gate_cleanup on a normal or interrupted exit, by gate_reap_orphans on the next run if
#     this process was killed.
#   * The gate's hygiene check runs at the end of every gate step and of every non-interactive
#     run, in the same container that did the work. Roots like /tmp and /dev/shm belong to one
#     container, so a check in a later container cannot see what an earlier one left: it would
#     print "clean" forever. An interactive `shell` has no end at which to check. The check
#     itself is invoked from the *copy* of the tree, the same copy the step tested.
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
#   gate               the whole gate of dev/handoff.md §5, one summary at the end
#   suite              gofmt, vet, build, go test -count=1
#   test2              go test -count=2 and -count=2 -shuffle=on
#   race               CC=clang go test -race -count=1
#   corpus             go test -run TestAC3ParityCorpus -v -count=1
#   retry              the collision-window test alone; a skip is red
#   crash              the AC-14 SIGKILL test alone; a skip is red, because inside the
#                      gate /srv/data is a disk and the crash window must exist there
#   baseline           re-record in fresh /scratch, report drift, touch no golden file
#   portbuild          scripts/portbuild.sh
#   docrefs            scripts/docrefs.py
#   dupecomments       scripts/dupecomments.sh (a comment paragraph pasted twice)
#   nfr9               the 500-line limit of NFR-9
#   hygiene            the shared-root check (also appended to every other command)
#   mutants [names...] scripts/mutants.py; --affected=<git range> runs the rows of the
#                      changed files only, and says so in its header
#   ac15               AC-15: a million-file tree moved by one rename, counted under strace
#   root               the root-only set of stage 5 as `--user 0`; a skip is red, because
#                      these cases only mean anything as root and skipping is how they would
#                      pretend to have run
#   disk               measure fsync where AC-18 looks for it, and the NFR-2 per-operand move
#   shell              interactive shell in the copied tree (no hygiene check: it has no end)
#   run CMD            any other command, with the tree copied first
#
# Every non-interactive run leaves a log in work/gate-<name>-<run id>.log on the host. It is the
# daemon's copy of the container's output, written after the run, so redirecting the command's
# stdout to a file is no longer how a log is obtained — the file gate.sh names is the one to
# cite in a report, and `docker logs -f <container>` is how to watch a run in another terminal.
#
# Environment: TRASH_GATE_IMAGE (image tag), TRASH_GATE_SCRATCH_VOLUME, TRASH_GATE_DATA_VOLUME
# and TRASH_GATE_CACHE_VOLUME — the last three take docker *volume names*, not paths (validated
# below) — and TRASH_GATE_LOG_DIR, where the daemon's copy of a run's output is saved (`none` or
# `off` to keep no file at all).
#
# usage (inside the container, called by the host side): scripts/gate.sh _inside <step> [args]
set -u

IMAGE=${TRASH_GATE_IMAGE:-trash-gate:dev}
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P) || exit 1
# The repository is the only host path this script ever mounts, and it is derived from where the
# script itself lives. Derived paths deserve a check before they reach a `-v`: a copy of this file
# run from, say, /tmp resolves `..` to `/`, and the gate would have mounted the host's root
# read-only into the container — read-only is still not the statement "only the repository is
# mounted" that the documentation makes. Anything that is not a trash checkout stops here.
if [[ $repo == *','* || $repo == *'"'* || $repo == *$'\n'* ]]; then
	echo 'gate: checkout path cannot be passed safely to Docker --mount' >&2
	exit 1
fi
if [ ! -d "$repo/src" ] || [ ! -f "$repo/scripts/gate.sh" ]; then
	echo "gate: $repo is not this project's checkout (expected a src/ directory and scripts/gate.sh)" >&2
	echo "gate: the only host path the gate mounts is the repository; run the script from inside it" >&2
	exit 1
fi

# ---------------------------------------------------------------------------------------
# host side
# ---------------------------------------------------------------------------------------

# Scratch and the dataset root are volumes, not directories of the container's overlay. That
# is not tidiness. Several tests put their test basket at the root of the filesystem holding
# the operand — on a developer machine that means inside /tmp, because /tmp is a mount point
# there — and with the operand inside the overlay the root of that filesystem is /, so such a
# test asks permission to write at / and fails for a reason that has nothing to do with the
# code. Mounting /dev/shm as a real tmpfs is exactly why that case passed while /tmp and
# /srv/data failed. A volume is also an ordinary filesystem, which is what the corpus requires
# (FR-22), where a tmpfs at /scratch would not be.
#
#   /tmp      a tmpfs, because /tmp is a tmpfs on a developer machine: the same mountinfo
#             answer, the same filesystem root
#   /scratch  TMPDIR, an ordinary filesystem on a real disk
#   /srv/data   the root the AC names. As a volume it is disk-backed, and the collision window
#             of AC-18 needs that: measured here, about 5 ms per fsync against about a
#             microsecond on tmpfs. The retry branch is observed rather than skipped, and M12
#             has something to be caught by.
SCRATCH_VOL=${TRASH_GATE_SCRATCH_VOLUME:-trashgate-scratch}
DATA_VOL=${TRASH_GATE_DATA_VOLUME:-trashgate-data}

# The build cache is a volume of its own, shared by runs. It is the one thing here that is
# allowed to survive a run, because it is content-addressed: a stale cache cannot change what a
# compile produces, only how long it takes, and without it every container of a `gate` pays a
# cold build (measured: 6.4 s for `go build -o trash ./src`, and a full `gate` starts thirteen
# containers: twelve steps in the loop plus `disk`).
# Concurrency is not a reason to worry either — go's cache is built for concurrent use, and run
# ids keep the *test* scratch of two runs apart regardless.
CACHE_VOL=${TRASH_GATE_CACHE_VOLUME:-trashgate-gocache}

# A run owns one id, and its two scratch volumes carry it. This is what makes the hygiene check
# mean "this run left something behind": on the shared volumes it could only mean "some run left
# something behind", which is why two agents each spent an hour chasing a `left behind` that
# belonged to the other one.
run_id=$(date +%Y%m%dT%H%M%S)-$$-$RANDOM
run_scratch=${SCRATCH_VOL}-${run_id}
run_data=${DATA_VOL}-${run_id}
# `<uid>:<starttime>` of this process, recorded on every object the run creates so that a later
# run can tell "that pid is somebody else now" from "that pid is still the owner". Filled in by
# docker_check, where the functions it needs are already defined. Empty means no identity, and an
# object without an identity is never reclaimed — see gate_reap_orphans.
gate_owner=

# Where the daemon's copy of a run's output is saved on the host. Reports cite this file.
log_dir=${TRASH_GATE_LOG_DIR:-$repo/work}

# A docker volume name, and only that. `-v NAME:/dst` would take a path just as happily, and a
# path becomes a read-write bind of a host directory — with the container's uid 1000 equal to
# the host user's, that is the whole home directory, writable, inside the "hermetic" gate. The
# name is validated here and the mount below says type=volume, so both halves refuse a path.
check_volume_name() {
	# Defaults rather than bare `$2`: the script runs under `set -u`, and an unbound variable here
	# aborts inside the *error path* — the one place a readable message is the whole point. Two
	# earlier defects in this file were of exactly that shape.
	local name=${1:-} var=${2:-the TRASH_GATE_* volume variable}
	if [[ ! "$name" =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ ]]; then
		echo "gate: $var must be a docker volume name (letters, digits, . _ -), got: $name" >&2
		echo "gate: a host path is never mounted; this is the rule, not a limitation" >&2
		exit 1
	fi
}

# type=volume is not enough: a named local volume can itself bind a host path.
ensure_volume() {
	local vol=$1 label=${2:-} actual
	if [ -n "$label" ]; then
		if docker volume inspect "$vol" >/dev/null 2>&1; then
			echo "gate: fresh scratch volume already exists: $vol" >&2
			return 1
		fi
		docker volume create --driver local --label "$GATE_LABEL=$label" --label "$GATE_OWNER=$gate_owner" "$vol" >/dev/null || return 1
	elif ! docker volume inspect "$vol" >/dev/null 2>&1; then
		docker volume create --driver local "$vol" >/dev/null || return 1
	fi
	actual=$(docker volume inspect --format '{{.Driver}}:{{.Scope}}:{{len .Options}}' "$vol") || return 1
	if [ "$actual" != local:local:0 ]; then
		echo "gate: $vol is not a plain local Docker volume" >&2
		return 1
	fi
	if [ -n "$label" ]; then
		actual=$(docker volume inspect --format "{{index .Labels \"$GATE_LABEL\"}}:{{index .Labels \"$GATE_OWNER\"}}" "$vol") || return 1
		[ "$actual" = "$label:$gate_owner" ] || return 1
	fi
}

# What a killed run leaves behind, and how it is reclaimed. A trap cannot run in a process that
# was SIGKILLed, so an interrupted `gate.sh` leaves its container running and its two volumes
# attached to it — and `docker system prune` does not touch a volume that a container references,
# so those names accumulate on a developer machine.
#
# Two questions are answered here, and both were gotten wrong in the first version of this
# function, which is why the answers are now exact rather than heuristic.
#
#  1. Is this object ours? By **label**, not by name. `--filter name=trash-gate-` is a substring
#     match, and a container named `zz-not-ours-trash-gate-ish` — created by something else
#     entirely, on a machine where this script is not the only docker user — matched it and was
#     deleted. A name can also be *shaped* like ours by accident; a label only says ours if we
#     said so. Every object this script creates carries `$GATE_LABEL=<run id>`, and the reaper
#     selects on the label key alone.
#  2. Is its owner gone? By the identity the object recorded when it was created — `$GATE_OWNER`
#     holds `<uid>:<starttime>` of the process that made it — and by /proc for that pid today.
#     This is where three earlier versions deleted somebody's live work: `kill -0` (EPERM on a live
#     process of another uid looked like death), then `ps` ("no such process", "another user" and
#     "the check could not run" collapsed into *reclaim*), then a guess about the shape of the
#     command line (`bash --norc scripts/gate.sh` is a real invocation of this script, and it was
#     not recognised as one, so a live run had its container and both scratch volumes taken).
#     Command-line shape is not evidence of anything, and it is gone from this function.
#
# Three answers, and only `1` reaches a destructive command:
#   0 — the recorded owner is alive: same uid, same pid, same starttime.
#   1 — the recorded owner is provably gone: no such pid, or that pid now belongs to a process
#       that started at a different moment (a recycled pid). Nothing else answers 1.
#   2 — cannot tell: no /proc, unreadable entries, a uid that is not ours, an object created
#       before identities were recorded. Left alone and reported by name.
# starttime rather than argv is also what stops an orphan from living forever: a pid reused by an
# unrelated process — `tail -f scripts/gate.sh`, say — answers 1 on identity, without this function
# having to know what that process was doing.
GATE_LABEL=ru.linux-trash.gate-run
GATE_OWNER=ru.linux-trash.gate-owner

# Field 22 of /proc/<pid>/stat — the moment the process started, in clock ticks since boot.
# Combined with the pid it identifies a process for as long as the machine is up, and it cannot be
# forged by whatever else is running. Field 2 is `(<comm>)` and a comm may contain spaces and
# parentheses, so everything up to the last ") " is dropped first and the field index shifts.
gate_starttime() {
	local stat_line=$1 rest
	rest=${stat_line##*) }
	case $rest in
	'') return 1 ;;
	esac
	# shellcheck disable=SC2086
	set -- $rest
	printf '%s\n' "${20:-}"
}

# `<uid>:<starttime>` for a pid, or nothing when the process is not ours to identify.
# The boot this process belongs to. Clock ticks since boot restart with every boot, so a pid and a
# starttime recorded before a reboot can be matched by an unrelated process after it — and the
# object then looks alive forever. The boot id makes that provable instead.
gate_boot_id() {
	local id
	id=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null) || return 1
	case $id in
	'' | all*zeros*) return 1 ;;
	esac
	printf '%s\n' "${id//[![:alnum:]]/}"
}

gate_owner_of() {
	local pid=$1 uid line start boot
	uid=$(stat -c '%u' "/proc/$pid" 2>/dev/null) || return 1
	line=$(cat "/proc/$pid/stat" 2>/dev/null) || return 1
	start=$(gate_starttime "$line") || return 1
	[ -n "$start" ] || return 1
	boot=$(gate_boot_id) || return 1
	printf '%s:%s:%s\n' "$uid" "$start" "$boot"
}

# 0 = the recorded owner is alive, 1 = it is provably gone, 2 = cannot tell.
#
# The questions are asked in one order, and the order is the contract:
#   - no /proc at all, an unreadable pid, or a pid owned by another uid → 2. Nothing was proven,
#     and an object that is not ours to judge is not ours to remove.
#   - the pid is simply not there → 1, and that is decided BEFORE the identity is read. A process
#     that does not exist cannot be the owner whether or not the object carries an identity, so an
#     object written before identities existed is reclaimed here rather than left forever. This is
#     the one place where a broken or absent identity does not buy the object a reprieve, and the
#     docs say so in these words: an identity is only asked about while the pid is alive.
#   - the pid is alive: the identity decides, and any damage to it answers 2. Fields that are not
#     what the format promises (a missing starttime, a starttime that is not a number, the wrong
#     number of fields) prove nothing, and "cannot tell" must not be allowed to mean "delete" —
#     that collapse is what each earlier round deleted a live run with.
# A zombie owner (killed, never reaped by its parent) keeps its pid and its starttime, so it answers
# 0 and its objects wait for the next run. That is the conservative direction, and it is deliberate.
gate_run_state() {
	local run_id=$1 owner=$2 pid uid now want_uid want_rest want_start want_boot now_boot now_rest
	pid=${run_id#*-}
	pid=${pid%%-*}
	case $pid in
	'' | *[!0-9]*) return 2 ;;
	esac
	# `-e /proc/self`, not `-d /proc`: with /proc unmounted the mount point is still a directory,
	# so a directory test never fires and a live owner was reported dead (a finding of its own).
	[ -e /proc/self ] || return 2
	[ -d "/proc/$pid" ] || return 1
	uid=$(stat -c '%u' "/proc/$pid" 2>/dev/null) || return 2
	case $uid in
	'' | *[!0-9]*) return 2 ;;
	esac
	# Not our uid, so not ours to judge and not ours to remove. On a shared daemon a second user's
	# `gate.sh` labels objects with these same keys, because the keys are constants.
	[ "$uid" = "$(id -u)" ] || return 2
	# The identity recorded when the object was created: `<uid>:<starttime>:<boot id>`. Every field
	# is checked before any of it is compared: a half-empty identity must answer 2, not "different
	# from the live one", which would answer 1 and remove the scratch of a run that is still going.
	case $owner in
	*:*:*) ;;
	*) return 2 ;;
	esac
	want_uid=${owner%%:*}
	want_rest=${owner#*:}
	case $want_rest in
	*:*:*) return 2 ;; # more fields than the format has
	esac
	want_start=${want_rest%%:*}
	want_boot=${want_rest##*:}
	case $want_start in
	'' | *[!0-9]*) return 2 ;;
	esac
	case $want_boot in
	'' | *:*) return 2 ;;
	esac
	[ "$want_uid" = "$uid" ] || return 2
	now=$(gate_owner_of "$pid" 2>/dev/null) || return 2
	case $now in
	"$want_uid":*) ;;
	*) return 1 ;; # same pid now belongs to a process of somebody else: our owner is gone
	esac
	now_rest=${now#*:}
	# Compare the boot first: it is one value and it settles the reboot case. Recorded on an
	# earlier boot means that process ended when the machine went down, whatever the pid is doing
	# today, so this is a proven death rather than a guess.
	now_boot=${now_rest##*:}
	case $now_boot in
	'') return 2 ;; # this machine cannot even report its own boot: nothing was proven
	esac
	if [ "$want_boot" != "$now_boot" ]; then
		return 1
	fi
	# Same boot, so the starttime is comparable: same value means the very process that made this
	# object is still running on this pid.
	if [ "${now_rest%%:*}" = "$want_start" ]; then
		return 0
	fi
	# Same pid, different process on the same boot: the pid was recycled and its owner ended.
	return 1
}

gate_reap_orphans() {
	local name run_id owner state unknown=0
	# `while read` rather than `for x in $(…)`: the list is read as lines, so nothing here depends
	# on word splitting or on the shell expanding a name that looks like a glob. (Docker names
	# cannot contain spaces after all — that was the stated reason, and it was wrong; the loop is
	# kept because reading a list line-by-line is what it is.)
	while IFS= read -r name; do
		[ -n "$name" ] || continue
		run_id=$(docker inspect --format "{{ index .Config.Labels \"$GATE_LABEL\" }}" "$name" 2>/dev/null)
		owner=$(docker inspect --format "{{ index .Config.Labels \"$GATE_OWNER\" }}" "$name" 2>/dev/null)
		state=0
		gate_run_state "$run_id" "$owner" || state=$?
		case $state in
		0) continue ;;
		1) ;; # the only answer that removes anything
		*)
			echo "gate: leaving $name alone: its label says it is ours, but its owner $run_id cannot be checked"
			unknown=$((unknown + 1))
			continue
			;;
		esac
		echo "gate: the run $run_id is gone; reclaiming the container $name it left"
		docker rm -f "$name" >/dev/null 2>&1 || echo "gate: could not remove $name; a later run will try again"
	done < <(docker ps -a --filter "label=$GATE_LABEL" --format '{{.Names}}' 2>/dev/null)
	# Volumes after the containers: while a container references a volume it is not dangling, and
	# that ordering keeps a live run's scratch out of reach. Dangling alone is still not enough —
	# between two steps of a `gate` the run's own volumes have no container for a moment — so the
	# owner check is applied to volumes too, and this run's own ids are excluded by name.
	local vol
	while IFS= read -r vol; do
		[ -n "$vol" ] || continue
		[ "$vol" = "$run_scratch" ] && continue
		[ "$vol" = "$run_data" ] && continue
		run_id=$(docker volume inspect --format "{{ index .Labels \"$GATE_LABEL\" }}" "$vol" 2>/dev/null)
		owner=$(docker volume inspect --format "{{ index .Labels \"$GATE_OWNER\" }}" "$vol" 2>/dev/null)
		state=0
		gate_run_state "$run_id" "$owner" || state=$?
		case $state in
		0) continue ;;
		1) ;;
		*)
			echo "gate: leaving $vol alone: its label says it is ours, but its owner $run_id cannot be checked"
			unknown=$((unknown + 1))
			continue
			;;
		esac
		echo "gate: the run $run_id is gone; removing the scratch volume $vol it left"
		docker volume rm "$vol" >/dev/null 2>&1 || echo "gate: could not remove $vol; a later run will try again"
	done < <(docker volume ls -q --filter "label=$GATE_LABEL" --filter dangling=true 2>/dev/null)
	# Objects we could not attribute are a leak this script has noticed and cannot close, and the
	# count says so once — silently keeping them would be the same silence this function replaced.
	[ "$unknown" = 0 ] ||
		echo "gate: $unknown object(s) left alone because their owner could not be checked; see the lines above"
}

# Whether the docker endpoint is a socket on this machine. Two promises the gate makes are about
# this machine: it mounts this repository into the container, and it decides that an owner is dead
# by reading this machine's /proc. Against DOCKER_HOST=ssh://… or tcp://…, the mount is a path on
# the remote host — so the container would build and test whatever happens to live there and call
# it green — and "pid 1234 is gone" says nothing about the machine where the volumes actually are.
# The endpoint is therefore asked once, and everything past it assumes a local daemon.
gate_daemon_is_local() {
	local host
	if [ -n "${DOCKER_CONTEXT:-}" ] || [ -z "${DOCKER_HOST:-}" ]; then
		host=$(docker context inspect -f '{{.Endpoints.docker.Host}}' 2>/dev/null) || return 1
	else
		host=$DOCKER_HOST
	fi
	case $host in
	unix://*) return 0 ;;
	esac
	return 1
}

# Only what talking to the daemon needs: a reachable local endpoint. The image check below
# belongs to the steps that *run* an image, not to `build`, which creates it: a build that
# required the image to exist first is a build that can never run on a machine without it.
docker_daemon_check() {
	if ! gate_daemon_is_local; then
		echo "gate: the docker endpoint is not a local unix socket (see: docker context ls)" >&2
		echo "gate: the gate mounts this machine's repository and judges owners by this machine's" >&2
		echo "gate: /proc, so running it against another machine would test nothing and reclaim" >&2
		echo "gate: objects belonging to runs that are still alive. Refusing." >&2
		exit 1
	fi
	if ! docker info >/dev/null 2>&1; then
		echo "gate: the docker daemon is not reachable; the gate does not fall back to the host" >&2
		exit 1
	fi
}

docker_check() {
	docker_daemon_check
	# Identity of this run, recorded on what it creates. Without it a future run cannot tell
	# whether an object's owner is still alive, so the objects are kept forever — a leak we would
	# rather see than a reclaim built on a guess, and the reason it is said out loud.
	gate_owner=$(gate_owner_of $$ 2>/dev/null) || gate_owner=
	if [ -z "$gate_owner" ]; then
		echo "gate: this process has no /proc identity; objects left by an interrupted run will be"
		echo "gate: reported and left alone rather than reclaimed"
	fi
	if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
		echo "gate: image $IMAGE does not exist; run: scripts/gate.sh build" >&2
		exit 1
	fi
	check_volume_name "$SCRATCH_VOL" TRASH_GATE_SCRATCH_VOLUME
	check_volume_name "$DATA_VOL" TRASH_GATE_DATA_VOLUME
	check_volume_name "$CACHE_VOL" TRASH_GATE_CACHE_VOLUME
	# First reclaim what earlier runs left, then create this one's volumes: the reaper judges
	# volumes by "no container references this", and a volume of this run that exists before its
	# container does would match that description perfectly.
	gate_reap_orphans
	trap 'gate_cleanup; exit 143' INT TERM
	trap 'gate_cleanup' EXIT
	ensure_volume "$run_scratch" "$run_id" || exit 1
	gate_volumes+=("$run_scratch")
	ensure_volume "$run_data" "$run_id" || exit 1
	gate_volumes+=("$run_data")
	# The cache has no run label and is shared, but it must still be a plain local volume.
	ensure_volume "$CACHE_VOL" || exit 1
	# The trap above must not be inherited by the copy of this script running inside the
	# container: a subshell that exits would otherwise reclaim volumes its parent is still using.
	#
	# (Nothing inherits it today — the container gets its own bash — but the comment is here so
	# the next person who adds `set -E` knows why it is not allowed.)
}

# The copy step every container run begins with. tar rather than cp -a: as an unprivileged
# user cp -a fails to preserve ownership, and that noise hides the errors worth reading.
COPY='mkdir /work/trash && tar -C /src --exclude=./trash --exclude=./work -cf - . | tar -C /work/trash -xf - && cd /work/trash || exit 1'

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
if ! bash /work/trash/scripts/gate.sh _inside hygiene; then
	status=1
fi
# The marker has to be the very last thing the container prints, because it is what the host
# looks for to decide that it received the whole log. A sentinel made of the hygiene sentence
# cannot work: when hygiene fails, it prints the list of paths it found, and the last line of
# the log is a path — so a leftover fixture was reported to the user as "the log was lost", and
# the real diagnosis scrolled away above it.
echo "gate-end status=$status"
exit $status
EOS
)

# A log is complete when the last thing in it is the marker above. Anything else means the copy
# from the daemon stopped short, and a step whose log is short is not a green step.
gate_log_is_complete() {
	local last
	last=$(grep -v '^[[:space:]]*$' "$1" 2>/dev/null | tail -1)
	case $last in
	"gate-end status="*) return 0 ;;
	*) return 1 ;;
	esac
}

# The container this run started, so the trap can remove it. A detached container outlives the
# terminal that started it, and a gate whose Ctrl-C leaves a container running is a gate nobody
# dares to interrupt.
gate_container=
gate_keep_container=
# Whether this process created its scratch volumes at all: docker_check decides that, and the
# cleanup must not try to remove volumes belonging to a run that never got as far as creating
# them (a missing image exits through the same trap).
gate_volumes=()
gate_cleanup() {
	local rc=$?
	# A short log is the one case where the evidence has to outlive this process: the step is red,
	# the message tells the reader to read the container, and a trap that deletes it on the way out
	# makes that advice a lie one line after it was printed. `gate_keep_container` is set for that
	# case alone, and it keeps the scratch too — the container references it, and leaving half the
	# pair is not a witness.
	if [ -n "$gate_container" ] && [ -z "$gate_keep_container" ]; then
		docker rm -f "$gate_container" >/dev/null 2>&1
		gate_container=
	fi
	if [ "${#gate_volumes[@]}" -gt 0 ] && [ -z "$gate_keep_container" ]; then
		docker volume rm "${gate_volumes[@]}" >/dev/null 2>&1
		gate_volumes=()
	fi
	return $rc
}

run_container() {
	local name=${2:-run} body=${1:-} as_root=${3:-}
	local log=
	if [ -n "$log_dir" ] && [ "$name" != shell ]; then
		# `none` and `off` are an opt-out, not a directory name: the variable reads like one you
		# can turn off, and a relative value here would create a litter directory in whatever the
		# caller's working directory happened to be.
		case $log_dir in
		none | off) log_dir= ;;
		esac
	fi
	if [ -n "$log_dir" ] && [ "$name" != shell ]; then
		# The run id belongs in the file name: two runs of the same step in the same second are
		# possible now that scratch is private, and the second one used to overwrite the log of
		# the first while both reported themselves green — the artifact of a run is the very thing
		# this change exists to protect.
		if ! mkdir -p "$log_dir" 2>/dev/null; then
			echo "gate: cannot create the log directory $log_dir; a run whose log cannot be saved" >&2
			echo "gate: is not a green run. Fix the path, or set TRASH_GATE_LOG_DIR=none to say" >&2
			echo "gate: that no artifact is wanted." >&2
			return 1
		fi
		log=$log_dir/gate-${name}-${run_id}.log
	fi
	# The copy step keeps errexit — a tree that did not arrive must stop the run. The body runs
	# under its own `bash -o errexit`, so `cmd1; cmd2` stops at cmd1 and the status of that shell
	# is the body's status; then the hygiene check runs whatever happened, because a step that
	# failed while leaving nothing behind is still a failing step. The body travels in an
	# environment variable, so nothing here has to re-quote whatever the caller wrote.
	#
	# The name is printed before anything else runs: a long step is worth watching from a second
	# terminal, and `docker logs -f <name>` is the way to do it that does not depend on this
	# script's own output stream.
	if [ "$name" = shell ]; then
		docker run -it --rm --security-opt seccomp=unconfined \
			--mount "type=bind,src=$repo,dst=/src,readonly,bind-recursive=disabled" \
			--tmpfs /tmp \
			--mount "type=volume,src=$run_scratch,dst=/scratch" \
			--mount "type=volume,src=$run_data,dst=/srv/data" \
			-e TRASH_TEST_DISK_ROOT=/srv/data \
			--mount "type=volume,src=$CACHE_VOL,dst=/home/gate/.cache/go-build" \
			"$IMAGE" bash -o pipefail -c "$COPY
exec /bin/bash"
		return $?
	fi

	gate_container=trash-gate-${name}-${run_id}
	echo "container: $gate_container   (docker logs -f $gate_container)"
	# A step that has to run as root says so by name: run_step passes `root` as this function's
	# third argument, and only that argument adds the flag to this one `docker run` line. `--user
	# 0` is what makes the FR-13/FR-26 root branches of stage 5 testable, and the container still
	# has nothing but the read-only repository and its own disposable volumes.
	local -a as_root_args=()
	if [ "$as_root" = root ]; then
		as_root_args+=(--user 0)
	fi
	docker run -d --name "$gate_container" ${as_root_args[@]+"${as_root_args[@]}"} --label "$GATE_LABEL=$run_id" --label "$GATE_OWNER=$gate_owner" --security-opt seccomp=unconfined \
		--mount "type=bind,src=$repo,dst=/src,readonly,bind-recursive=disabled" \
		--tmpfs /tmp \
		--mount "type=volume,src=$run_scratch,dst=/scratch" \
		--mount "type=volume,src=$run_data,dst=/srv/data" \
		-e TRASH_TEST_DISK_ROOT=/srv/data \
		--mount "type=volume,src=$CACHE_VOL,dst=/home/gate/.cache/go-build" \
		-e GATE_BODY="$body" \
		"$IMAGE" bash -o errexit -o pipefail -c \
		"$COPY
$INNER" >/dev/null || { gate_container=; return 1; }

	# Live output first: a long step has to be readable while it runs, or everyone guesses from
	# the outside whether it is alive. A stream that stops arriving is no longer a lost log, and
	# that is the whole point of fetching the daemon's copy below.
	docker logs -f "$gate_container" 2>&1 &
	local follower=$!
	local rc
	rc=$(docker wait "$gate_container")
	wait "$follower" 2>/dev/null
	# The artifact: the daemon's own copy, asked for after the run ended. Unlike a redirected
	# stream, this cannot be caught mid-line by a dead terminal, and it is the text the report
	# cites.
	if [ -n "$log" ]; then
		if ! (set -o noclobber; docker logs "$gate_container" >"$log" 2>&1) ||
			! gate_log_is_complete "$log"; then
			echo "gate: the log of ${name} did not reach its last line; the step is not green" >&2
			echo "gate: what arrived is in $log" >&2
			# Not removed here: if the daemon's copy really is short, the container is the only
			# remaining witness. Deleting it in the same breath as the complaint destroys the thing
			# the complaint points at, and an earlier version did exactly that: it printed
			# "docker logs <name>" and then the EXIT trap removed the container, so the advice was
			# unreadable one line after being read. The trap is told to leave it, and the reader is
			# given the command that clears both the container and its scratch.
			gate_keep_container=1
			echo "gate: the container and its scratch are left for inspection:" >&2
			echo "gate:   docker logs $gate_container" >&2
			echo "gate:   docker rm -f $gate_container && docker volume rm $run_scratch $run_data" >&2
			rc=1
			return "$rc"
		fi
		echo "log: $log"
	fi
	docker rm -f "$gate_container" >/dev/null 2>&1
	gate_container=
	# A container that did not start at all reports no exit code, and an empty status must not
	# become a successful step.
	case $rc in
	'' | *[!0-9]*) rc=1 ;;
	esac
	return "$rc"
}

# The step's own name goes to run_container so the log and the container carry it, and the step
# is invoked through the gate.sh of the *copy* rather than /src: the copy is the tree the step
# is testing, and reading the host's live file at the end of a long run meant a script edited
# while a run was going changed the rules under the run that had already started.
run_step() {
	local name=${1:-run}
	# The first argument is both the display name of the step and the first word of what the
	# container runs, so it stays in the list: `run_step disk` has to reach `_inside disk`, and an
	# earlier version of this quoting shifted it away, which sent eleven steps out as
	# `_inside` with no step at all — every one of them red in under a second. Each argument is
	# quoted because the body is one string handed to `bash -c` in the container: without that,
	# `--affected='HEAD; …'` arrived there as a *command*. Contained in one container, still an
	# injection, and the fix is one printf.
	local body="bash /work/trash/scripts/gate.sh _inside" a
	for a in "$@"; do
		body+=" $(printf '%q' "$a")"
	done
	# The root step is the one that asks for uid 0: the ownership checks of stage 5 mean nothing
	# as uid 1000, and the flag is passed here rather than read from the environment so that a
	# stray variable in the caller's shell cannot quietly turn every step into a root step.
	if [ "$name" = root ]; then
		run_container "$body" "$name" root
	else
		run_container "$body" "$name"
	fi
}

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
		corpus) _this_corpus ;;
		retry) _require_tests_pass TestCollisionRetryTakesTheNextSuffix ;;
		crash) _this_crash ;;
		root) _this_root ;;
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
	out=$(gofmt -l src) || return 1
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
	_check "AC-21a live mount boundary" _require_tests_pass TestAC21aPurgeRefusesMountBoundaries || st=1
	# FR-29's real-mount witness lives here and not in the `root` step (the container is uid 0
	# without CAP_SYS_ADMIN and without a mount table of its own): a suite that skipped it
	# would be green with the rule unproved, so it is named where a skip is red.
	_check "FR-29/AC-11 live mounted subtree" _require_tests_pass TestMountedSubtreeRefusalOnRealMount || st=1
	# AC-29's live witness, for the same reason: FR-60 enumerates the mount table, and a
	# suite that skipped this would be green with the enumeration unproved on real
	# filesystems. The fixture tests of listall_test.go cover the reading half on any
	# machine; this is the half that needs two real mounts.
	_check "FR-60/AC-29 live two-filesystem listing" _require_tests_pass TestAC29AllFsOnRealMounts || st=1
	# FR-59/AC-28: the completion scripts are shell code, and the shells they are written
	# for are part of this image. A missing zsh or fish would make the tests skip, and a
	# skip here is the shape that reports a check which did not happen.
	_check "FR-59/AC-28 completion scripts in their shells" \
		_require_tests_pass TestBashCompletionFollowsTheOptionTable \
		TestFishCompletionFollowsTheOptionTable TestCompletionScriptsParseInTheirShells || st=1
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
# AC-3 is measured against. Behavioural drift fails; build-specific banner drift is informational.
#
_this_baseline() {
	local out status
	out=$(bash scripts/baseline.sh) || return 1
	printf '\nrecording: %s\n' "$out"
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


def is_banner(value):
    return (value.startswith(b"Usage: rm ") or
            value.startswith(b"rm (GNU coreutils) "))


cases = sorted(recorded.glob("*.json"))
if not cases:
    sys.exit("baseline: the recorded corpus is empty")
extra = sorted({f.name for f in other.glob("*.json")} - {f.name for f in cases})
if extra:
    sys.exit("baseline: unexpected cases: " + ", ".join(extra))
missing, banner, drift = [], [], []
for f in cases:
    g = other / f.name
    if not g.exists():
        missing.append(f.name)
        continue
    a, b = load(f), load(g)
    argv = base64.b64decode(a["args_b64"], validate=True).split(b"\0")
    asked = any(x in (b"--help", b"--version") for x in argv)
    for key in a:
        if key == "program_version":
            continue
        x, y = a[key], b.get(key)
        if isinstance(x, str) and key.endswith("_b64"):
            x = base64.b64decode(x, validate=True)
            y = base64.b64decode(y, validate=True) if isinstance(y, str) else y
        if x != y:
            # Both versions must actually print a banner. An earlier option
            # error can leave --help/--version in argv without producing one.
            both_banners = (asked and key == "stdout_b64" and
                            isinstance(y, bytes) and is_banner(x) and is_banner(y))
            (banner if both_banners else drift).append((f.name, key, x, y))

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
	status=$(git status --porcelain -- testdata) || return 1
	if [ -n "$status" ]; then
		printf 'baseline: the golden directory was modified; it must not be\n%s\n' "$status" >&2
		return 1
	fi
}

_this_nfr9() {
	# NFR-9: no file over 500 lines. The listing is printed too, so the number in a report can
	# be read off the same run that made the verdict.
	local counts bad
	counts=$(find src -name '*.go' -type f -exec wc -l {} +) || return 1
	[ -n "$counts" ] || { echo 'nfr9: no Go files counted' >&2; return 1; }
	( set -o pipefail; printf '%s\n' "$counts" | sort -n | tail -3 ) || return 1
	bad=$(awk '$1 > 500 && $2 != "total"' <<<"$counts") || return 1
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
	local found errors
	# /scratch is walked a few levels deep, the other roots are listed flat. The difference is
	# where a fixture can appear: the shared roots of this project are only ever written at the
	# top level (/tmp/.trash, /dev/shm/<uid>-style roots), while /scratch holds TMPDIR, and a test
	# that gives each of its parallel workers a directory of its own leaves `worker-7/.trash` two
	# levels down — invisible to a flat listing, and still litter. The depth is bounded so the walk
	# stays a listing: a recursive scan of the other roots is where the million-entry AC-15 dataset
	# lives, and a hygiene check that costs a filesystem crawl is a check someone will eventually
	# turn off.
	#
	# Errors are part of the answer. A walk that cannot read a directory reports nothing from it,
	# and a check that swallows that reports "nothing left" — which is a green step over an
	# unreadable leftover, the exact shape of "green when broken" this project forbids. So stderr
	# is kept, and a nonzero exit from the walk makes the check fail with the reason.
	error=$(mktemp /scratch/gate-output.XXXXXXXX) || {
		echo "hygiene: cannot create a temporary file to collect errors" >&2
		return 1
	}
	found=$(
		{
			find /scratch -mindepth 1 -maxdepth 4 \
				\( -name 'trash-ac*' -o -name 'gate-fsync-probe' -o -name '.trash' \) 2>"$error"
			for d in / /tmp /dev/shm /srv/data /var/tmp /work; do
				[ -r "$d" ] || {
					printf 'cannot read %s\n' "$d" >>"$error"
					continue
				}
				ls -A "$d" 2>>"$error" | sed "s|^|$d/|"
			done
		} | grep -e '/trash-ac' -e '/gate-fsync-probe$' -e '/\.trash$'
	)
	if [ -s "$error" ]; then
		echo "hygiene: the walk could not read something; refusing to call the container clean:" >&2
		sed 's/^/hygiene:   /' "$error" >&2
		return 1
	fi
	if [ -n "$found" ]; then
		printf 'left behind at a root of this container:\n%s\n' "$found" >&2
		return 1
	fi
	echo "nothing left at /scratch, /, /tmp, /dev/shm, /srv/data, /var/tmp, /work"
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
	# substitution dev/docker-gate.md section 2 describes for /srv/data.
	local out rc
	out=$(mktemp /scratch/gate-output.XXXXXXXX) || return 1
	if TMPDIR=/scratch TRASH_AC15_FILES=1000000 \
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
	return "$rc"
}

_this_crash() {
	# AC-14 is an assertion step that happens to live on a measured machine: the test
	# kills the program between the two phases of the journal, and the window it kills
	# into is the journal's fsync — milliseconds on the disk-backed /srv/data, microseconds
	# on a tmpfs. Inside the gate /srv/data is a disk (dev/docker-gate.md section 2), so a
	# skip here is a step that did not happen and is red, the way _this_ac15 treats its
	# skip. The fixture and its baskets are cleaned up by the test itself; hygiene, appended
	# to the same container, confirms nothing was left at /srv/data.
	local out rc verdict
	out=$(mktemp /scratch/gate-output.XXXXXXXX) || return 1
	if go test ./src/ -run '^TestAC14CrashBetweenPhasesKeepsEveryObject$' \
		-count=1 -timeout 10m -v >"$out" 2>&1; then
		rc=0
	else
		rc=1
	fi
	# The verdict line is required, not decoration (review 4a): a step whose test went
	# silent about what it proved has nothing to report green on.
	verdict=$(sed -n 's/^ *crash_test\.go:[0-9]*: //p' "$out" | grep '^AC-14' || true)
	[ -n "$verdict" ] && printf '%s\n' "$verdict"
	if grep -q '^--- SKIP' "$out"; then
		echo "AC-14 skipped, so the crash window was not exercised:"
		grep -A1 '^--- SKIP' "$out" | sed 's/^/  /'
		rc=1
	fi
	if [ "$rc" = 0 ] && [ -z "$verdict" ]; then
		echo "AC-14 printed no verdict line"
		rc=1
	fi
	if [ "$rc" = 0 ] && ! printf '%s' "$verdict" | grep -q 'every object accounted'; then
		echo "AC-14 reported success without reporting what it proved"
		rc=1
	fi
	[ "$rc" = 0 ] || sed -n '1,40p' "$out"
	return "$rc"
}

# _require_tests_pass runs the named tests and refuses to call the step green unless every one
# of them passed. A pattern that matches no test exits 0, and a test that skips exits 0 too:
# both are the shape that reports a check which did not happen. That is why the names are
# given here rather than discovered, and why the root step of stage 5 lists its set in full.
#
# The skip test is not anchored at the start of the line: Go indents a subtest's verdict by four
# spaces, so `^--- SKIP:` would let a table-row precondition skip *inside* a test count as the
# test having run. The case that skips that way is the one stage 5 keeps producing.
_require_tests_pass() {
	local t out rc=0 pattern='^(' sep=
	if [ $# -eq 0 ]; then
		echo "gate: no test was named; a step with nothing to run is not green" >&2
		return 1
	fi
	for t in "$@"; do
		pattern+="$sep$t"
		sep='|'
	done
	pattern+=')$'
	out=$(mktemp /scratch/gate-output.XXXXXXXX) || return 1
	if ! go test ./src/ -run "$pattern" -count=1 -v >"$out" 2>&1; then
		rc=1
	fi
	cat "$out" || return 1
	if grep -q -- '--- SKIP: ' "$out"; then
		echo "gate: a case skipped, and this step exists to run: $(grep -c -- '--- SKIP: ' "$out") skip(s)" >&2
		grep -- '--- SKIP: ' "$out" | sed 's/^/gate: /' >&2
		rc=1
	fi
	for t in "$@"; do
		grep -q "^--- PASS: ${t} " "$out" || {
			echo "gate: $t did not pass (failed, skipped or not run)" >&2
			rc=1
		}
	done
	return "$rc"
}

# The root-only set of stage 5, as dev/requirements.md §15 defines it. Every name here is a test
# that skips outside root and must therefore pass inside this step; adding a case to the set means
# adding it here, because the step proves what it ran rather than trusting the pattern to have
# matched.
_this_root() {
	# A separate Go cache and HOME: this step is root, and a root-owned entry in the cache volume
	# the other steps share would make later unprivileged runs fail on files they cannot write.
	export HOME=/scratch/root-home GOCACHE=/scratch/root-gocache
	mkdir -p "$HOME" "$GOCACHE"
	# The step's own precondition, in its own words: without this, a lost `--user 0` would surface
	# as "a case skipped" and send the reader to the test instead of to the flag.
	if [ "$(id -u)" != 0 ]; then
		echo "gate: the root step is running as uid $(id -u), not 0: --user 0 did not reach the container" >&2
		return 1
	fi
	_require_tests_pass \
		TestRootIsNeverAskedAboutWriteProtection \
		TestAC12RefusesABasketOfAnotherOwner
}

_this_corpus() {
	# The corpus is a parity check against the recorded behaviour of rm, and `go test -run`
	# exits 0 when the pattern matches no test: a renamed test would leave this step printing
	# "ok" for a check that did not happen. The verdict is read from the line the test prints
	# when it really compared something, the way _this_ac15 reads its measurement.
	local out rc
	out=$(mktemp /scratch/gate-output.XXXXXXXX) || return 1
	if go test ./src/ -run '^TestAC3ParityCorpus$' -v -count=1 >"$out" 2>&1; then
		rc=0
	else
		rc=1
	fi
	sed -n 's/^ *parity_test\.go:[0-9]*: //p' "$out" | grep -E '^AC-3: ' || true
	if grep -q '^--- SKIP' "$out"; then
		echo "the corpus skipped, so the comparison did not happen:"
		grep -A1 '^--- SKIP' "$out" | sed 's/^/  /'
		rc=1
	fi
	if [ "$rc" = 0 ] && ! grep -q 'AC-3: .* compared against the recorded baseline' "$out"; then
		echo "the corpus step reported success without reporting what it compared; no test named TestAC3ParityCorpus ran"
		rc=1
	fi
	[ "$rc" = 0 ] || sed -n '1,60p' "$out"
	return "$rc"
}

_this_disk() {
	if [ "$#" -gt 1 ] || [ "${1:-/srv/data}" != /srv/data ]; then
		echo 'disk: only the per-run /srv/data volume is supported' >&2
		return 1
	fi
	python3 - <<'PY'
import os, subprocess, sys, tempfile, time

root = '/srv/data'
# These fresh measurements live until the runner disposes of its data volume.
d = tempfile.mkdtemp(prefix='gate-disk.', dir=root)
samples = []
for i in range(5):
    with open(os.path.join(d, f'probe-{i}'), 'xb') as f:
        f.write(b'probe' * 200)
        start = time.time()
        f.flush()
        os.fsync(f.fileno())
        samples.append((time.time() - start) * 1e6)

bin_path = os.path.join(d, 'trash-bin')
subprocess.run(['go', 'build', '-o', bin_path, './src'], check=True)
basket = tempfile.mkdtemp(prefix='gate-disk-basket.', dir=root)
n = 200
env = dict(os.environ, TRASH_DIRNAME=os.path.basename(basket))
names = []
for i in range(n + 1):
    p = os.path.join(d, f'operand-{i:03d}')
    with open(p, 'xb') as f:
        f.write(b'probe' * 200)
    names.append(p)
r = subprocess.run([bin_path, names[0]], capture_output=True, env=env)
if r.returncode != 0:
    print('warmup move failed: ' + r.stderr.decode(errors='replace'), file=sys.stderr)
    sys.exit(1)
start = time.time()
r = subprocess.run([bin_path] + names[1:], capture_output=True, env=env)
elapsed = time.time() - start
if r.returncode != 0:
    print('move probe failed: ' + r.stderr.decode(errors='replace'), file=sys.stderr)
    sys.exit(1)
samples.sort()
median = samples[len(samples) // 2]
print(f"{root}: median fsync {median:.0f} us; TestCollisionRetryTakesTheNextSuffix needs >= 200 us")
per_operand = elapsed * 1e3 / n
print(f"{root}: single-operand move {per_operand:.1f} ms amortised over {n} operands in one run (NFR-2: under 20 ms on HDD); the run itself took {elapsed * 1e3:.0f} ms")
PY
}

# ---------------------------------------------------------------------------------------
# dispatch
# ---------------------------------------------------------------------------------------

if [ "${1:-}" = "_inside" ]; then
	source "$repo/scripts/gate-env.sh" && require_gate_container || exit 1
	shift
	_inside_step "$@"
	exit $?
fi

case ${1:-} in
	mutants)
		docker_check
		shift
		# `--affected=<git range>` runs only the rows whose target file the range touched. It
		# exists for the edit → check loop, where 3b cost three full matrices to verify a change
		# that concerned twenty rows. It is not a way to close a matrix: the runner labels the log
		# PARTIAL, still checks that every other row's pattern applies (a mutant that silently
		# stopped matching is worse than no mutant), and the full run on the final tree remains
		# what a report cites.
		range=
		rest=()
		for a in "$@"; do
			case $a in
			--affected=*) range=${a#--affected=} ;;
			*) rest+=("$a") ;;
			esac
		done
		if [ -n "$range" ] && [ ${#rest[@]} -eq 0 ]; then
			# The range reaches this script from the command line, and a git revision is a small,
			# boring alphabet: refusing anything else up front is cheaper than trusting that no
			# later step quotes the string again.
			case $range in
			-*)
				# Option-shaped input reaches `git diff` as an option, not as a range: `--affected=-p`
				# turned git's diff into a working-tree diff and sent the caller on a full matrix
				# thinking it was a selection. No git revision begins with a dash.
				echo "gate: '$range' looks like an option, not like a git range" >&2
				exit 1
				;;
			*[!A-Za-z0-9@^_.~/-]*)
				echo "gate: '$range' is not something a git range is made of" >&2
				exit 1
				;;
			esac
			# The range is resolved before anything is concluded from it. `git diff` on a range it
			# cannot read fails with `fatal: bad revision` and prints nothing, and in a pipeline the
			# status of that command is the status of `paste` — so a typo in a sha arrived here as
			# "no row is affected" and exit 0: the answer to "does this change need the matrix?"
			# was a green "no". The same output as a docs-only range, which really does need
			# nothing. An unresolvable range is now an error, with git's own words.
			# `-c core.quotePath=false` for both listings: by default git answers a non-ASCII path
			# with an octal escape inside quotes, and that string is not a path the runner can match
			# a row against. The selection is by file name, so names must arrive as names.
			if ! changed=$(git -C "$repo" -c core.quotePath=false diff --name-only "$range" -- src); then
				echo "gate: $range is not a range git can read, so the selection did not happen" >&2
				echo "gate: the matrix is closed only by a full run: scripts/gate.sh mutants" >&2
				exit 1
			fi
			untracked=$(git -C "$repo" -c core.quotePath=false ls-files --others --exclude-standard -- src | paste -sd, -)
			changed=$(printf '%s,%s' "$changed" "$untracked" | sed 's/^,//; s/,$//; s/,,/,/' | paste -sd, -)
			if [ -z "$changed" ]; then
				echo "gate: $range touches nothing under src/, so no row of the matrix is affected"
				echo "gate: the matrix itself stays closed only by a full run: scripts/gate.sh mutants"
				exit 0
			fi
			# A changed *test* file is a different matter from a changed source file. Rows are
			# selected by the file they mutate, but a test is what kills a mutant in any other
			# file: rewriting src/parity_test.go can rescue a mutant in src/move.go, and a
			# selection that ran only the parity rows would report a green matrix built on rows
			# nobody re-checked. So the moment a test file is in the range, the honest answer is
			# the full matrix, and the reason is said out loud rather than left as a silent lie.
			case $changed in
			*_test.go*)
				echo "gate: $range touches test files, and a test can kill a mutant in any file:"
				echo "gate:   $changed"
				echo "gate: selection by file would under-select, so this is the full matrix"
				run_step mutants
				exit $?
				;;
			esac
			rest=("--files=$changed" "--selected-by=git-diff:$range+untracked")
			echo "gate: --affected $range -> rows of: $changed"
		elif [ -n "$range" ]; then
			# Two selection methods at once is a question, not an instruction, and guessing which
			# one the caller meant is how a partial run starts meaning something else.
			echo "gate: --affected and named rows cannot be combined: $range and ${rest[*]}" >&2
			echo "gate: pick one — a range, or the rows to run" >&2
			exit 1
		fi
		run_step mutants "${rest[@]:+${rest[@]}}"
		exit $?
		;;
	build)
		# Same reason as everywhere else: `docker build` against a remote daemon builds an image
		# there, from a context that is not this tree. The endpoint check belongs to any step that
		# talks to the daemon; the image check does not — `build` is what creates the image.
		# The Dockerfile lives under scripts/, not at the repository root: a root Dockerfile reads
		# as "this is how the program is built in a container", and this image is the gate's test
		# environment, not a way to build `trash` (the program is `go build -o trash ./src`).
		docker_daemon_check
		docker build -t "$IMAGE" -f "$repo/scripts/Dockerfile" "$repo"
		;;
	gate)
		docker_check
		status=0
		# The matrix is deliberately not in this list: it is its own long run, and the summary
		# says so rather than leaving it out silently. `scripts/gate.sh mutants` runs it.
		for step in suite test2 corpus retry crash race baseline portbuild docrefs dupecomments nfr9 ac15; do
			printf '\n\033[1m==== %s ====\033[0m\n' "$step"
			start=$(date +%s)
			if run_step "$step"; then
				printf '%s\n' "---- ${step}: ok ($(( $(date +%s) - start ))s)"
			else
				printf '%s\n' "---- ${step}: FAILED ($(( $(date +%s) - start ))s)"
				status=1
			fi
		done
		printf '\n\033[1m==== disk (the AC-18 filesystem) ====\033[0m\n'
		run_step disk || status=1
		printf '\n\033[1m==== gate summary ====\033[0m\n'
		if [ "$status" = 0 ]; then
			echo "every step passed; the collision retry was observed"
			echo "the mutation matrix is a separate run: scripts/gate.sh mutants"
			echo "the root-only set of stage 5 is a separate run: scripts/gate.sh root"
		else
			echo "at least one step failed; the numbers above are from the container, not the host"
		fi
		exit $status
		;;
	shell)
		docker_check
		run_container "" shell
		;;
	run)
		shift
		# An empty command would have started a container, run nothing, passed hygiene, and
		# reported the step green. A step that did not happen is red — the same rule the gate
		# applies to a check it could not perform.
		if [ $# -eq 0 ] || [ -z "${*// /}" ]; then
			echo "gate: run needs a command; an empty one would report a step that did not happen" >&2
			exit 1
		fi
		docker_check
		run_container "$*" run
		;;
	*)
		for known in suite test2 race corpus retry crash baseline portbuild docrefs dupecomments nfr9 ac15 hygiene \
			mutants disk root; do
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
