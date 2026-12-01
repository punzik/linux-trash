#!/usr/bin/env bash
#
# baseline.sh — record the reference behaviour of GNU rm into
# testdata/rm-baseline, one JSON file per case.
#
# The corpus is the ground truth for the parity tests (AC-3) and for the name
# quoting rules (FR-10); see docs/requirements.md §13. It records what rm does,
# not what trash does.
#
# Safety: every case runs inside a throwaway directory under $TMPDIR and only
# operands relative to that directory are ever passed to rm, so no case can
# reach anything outside it. The "-r /" failsafe is deliberately NOT recorded by
# execution; its wording comes from work/coreutils (gl/lib/root-dev-ino.h:33-45)
# and is checked as a static fixture instead.
#
# Cases are recorded for an unprivileged user only: prompts and permission
# errors differ for uid 0 (FR-13), so a root run refuses before it touches the
# output directory — the corpus is removed and rewritten on a normal run, so a
# refusal that happens afterwards would already have destroyed the ground truth.
#
# usage: scripts/baseline.sh [output-dir]
#        RM=/path/to/rm scripts/baseline.sh        # pick a specific rm
set -u

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
out=${1:-$root/testdata/rm-baseline}
prog=${RM:-rm}

if ! command -v "$prog" >/dev/null 2>&1; then
	echo "baseline: '$prog' not found (set RM=/path/to/rm)" >&2
	exit 1
fi
if ! command -v base64 >/dev/null 2>&1; then
	echo "baseline: base64 not found" >&2
	exit 1
fi

# The root refusal comes here, before the output directory is touched, because the
# first thing the script does with that directory is delete the corpus inside it. A
# corpus is the ground truth of AC-3: a script that promised "a root run records
# nothing" and then removed 118 recorded cases, wrote root-flavoured expectations in
# their place and exited 1 was lying in the one place the project trusts blindly.
# The per-case check below stays as a second line: if this guard is ever moved, cases
# skip instead of recording uid-0 behaviour.
if [ "$(id -u)" = 0 ]; then
	echo "baseline: running as root, nothing recorded (prompts and permission" >&2
	echo "          errors differ for uid 0); re-run as an unprivileged user" >&2
	echo "baseline: $out was not created and nothing in it was removed" >&2
	exit 1
fi

mkdir -p "$out"
rm -f "$out"/*.json

prog_version=$("$prog" --version 2>/dev/null | head -1)
[ -n "$prog_version" ] || prog_version="unknown"

if [ "$(id -u)" = 0 ]; then is_root=1; else is_root=0; fi
have_python3=0
command -v python3 >/dev/null 2>&1 && have_python3=1

recorded=0
skipped=0

# run_case <name> <setup> [args...]
#   <setup> is a sh snippet executed in the scratch directory first; stdin is
#   /dev/null; stdout/stderr/exit are captured byte-exactly as base64.
run_case() {
	local name=$1 setup=$2
	shift 2
	# Consume and clear the operand marker. Clearing matters: with bash <= 4.4 a
	# VAR=x func assignment survives the call, which would otherwise stamp the
	# previous case's operand onto later cases.
	local operand_b64=${OPERAND_B64:-}
	unset OPERAND_B64

	if [ "$is_root" = 1 ]; then
		echo "skip  $name (a non-root run is required)"
		skipped=$((skipped + 1))
		return 0
	fi

	local dir
	dir=$(mktemp -d "${TMPDIR:-/tmp}/trash-baseline.XXXXXX") || {
		echo "baseline: mktemp failed" >&2
		exit 1
	}
	if ! (
		cd "$dir" || exit 1
		umask 022
		eval "$setup"
	); then
		echo "baseline: setup failed for $name" >&2
		rm -rf "$dir"
		exit 1
	fi

	(
		cd "$dir" || exit 1
		LC_ALL=C "$prog" "$@" </dev/null >"$dir/.stdout" 2>"$dir/.stderr"
	)
	local code=$?

	# Restore permissions before deleting, so setups that chmod 000 clean up.
	(cd "$dir" && chmod -R u+rwX .) >/dev/null 2>&1
	(cd "$dir" && chmod -R u+rwX .) >/dev/null 2>&1

	local args_b64 setup_b64 stdout_b64 stderr_b64
	# The argument vector is stored NUL-separated with one trailing NUL, so
	# readers drop the final empty field; an empty args_b64 means "no operands".
	if [ "$#" -eq 0 ]; then
		args_b64=""
	else
		args_b64=$(printf '%s\0' "$@" | base64 -w0)
	fi
	setup_b64=$(printf '%s' "$setup" | base64 -w0)
	stdout_b64=$(base64 -w0 <"$dir/.stdout")
	stderr_b64=$(base64 -w0 <"$dir/.stderr")

	printf '{\n  "case": "%s",\n  "program": "%s",\n  "program_version": "%s",\n  "env": "LC_ALL=C, stdin=/dev/null, cwd=scratch",\n  "args_b64": "%s",\n  "operand_b64": "%s",\n  "setup_b64": "%s",\n  "exit": %d,\n  "stdout_b64": "%s",\n  "stderr_b64": "%s"\n}\n' \
		"$name" "$(basename "$prog")" "$prog_version" \
		"$args_b64" "$operand_b64" "$setup_b64" "$code" "$stdout_b64" "$stderr_b64" \
		>"$out/$name.json"

	rm -rf "$dir"
	recorded=$((recorded + 1))
	echo "record $name (exit $code)"
}

# create_name_py <name-b64> -> sh snippet creating an empty file with that name.
create_name_py() {
	printf '%s' "python3 -c 'import base64,os;os.close(os.open(base64.b64decode(\"$1\").decode(\"utf-8\",\"surrogateescape\"),os.O_CREAT|os.O_WRONLY))'"
}

# name_case <case-name> <exact operand> [extra setup]
#   creates a file whose name is exactly <operand> and records
#   "rm -v -- <operand>". The name reaches the file-creation helper as base64,
#   so no shell quoting can distort control bytes or invalid UTF-8.
name_case() {
	local case=$1 name=$2 extra=${3:-}
	if [ "$have_python3" != 1 ]; then
		echo "skip  $case (python3 missing)"
		skipped=$((skipped + 1))
		return 0
	fi
	local nb64 setup
	nb64=$(printf '%s' "$name" | base64 -w0)
	setup=$(create_name_py "$nb64")
	[ -n "$extra" ] && setup="$setup; $extra"
	OPERAND_B64="$nb64" run_case "$case" "$setup" -v -- "$name"
	unset OPERAND_B64
}

# ---------------------------------------------------------------- arguments ---
run_case no-operand-f 'true' -f
run_case no-operand 'true'
run_case no-preserve-root-abbrev 'true' --no-pre .
run_case preserve-root-bad-arg 'touch f' --preserve-root=nope f
run_case interactive-bad-when 'touch f' --interactive=sometimes f
run_case unrecognized-option 'true' --bogus
run_case invalid-short-option 'touch f' -n f
run_case leading-hyphen 'touch -- -foo' -foo
run_case leading-hyphen-v 'touch -- -foo' -v -- ./-foo
# Informational options act where they appear: getopt stops at --help/--version,
# so a later bad option is never seen, while an earlier one still fails.
run_case force-with-arg 'touch f' --force=yes f
run_case recursive-with-arg 'touch f' --recursive=no f
run_case version-then-bogus 'true' --version --bogus
run_case f-then-version 'true' -f --version
run_case operand-then-version 'true' operand --version
run_case version-then-dashdash 'true' --version -- f
run_case dashdash-version 'touch -- --version' -- --version
run_case bogus-then-version 'true' --bogus --version
run_case help-then-bogus 'true' --help --bogus
run_case bogus-then-help 'true' --bogus --help
run_case missing 'true' missing
run_case missing-force 'true' -f missing
run_case dup-operand 'touch dup' -v dup dup

# ------------------------------------------------------------------ operands ---
run_case dot-plain 'true' .
run_case dot-component 'mkdir dir' dir/.
run_case dotdot-component 'mkdir dir' dir/..
run_case dir-no-r 'mkdir d' d
run_case dir-force-no-r 'mkdir d' -f d
run_case dir-d-nonempty 'mkdir -p nn/sub' -d nn
run_case dir-d-empty-v 'mkdir e' -v -d e
run_case dir-trailing-slash 'mkdir d' d/
run_case unreadable-dir 'mkdir -p u/sub; chmod 000 u' -v -r u

# ------------------------------------------------------------------- quoting ---
# Names are built with bash ANSI-C quoting ($'\n'), which keeps exact bytes
# without going through command substitution (that would strip newlines).
name_case q-space $'a b'
name_case q-single $'a\'b'
name_case q-double $'a"b'
name_case q-both $'a"b\'c'
name_case q-newline $'a\nb'
name_case q-tab $'a\tb'
name_case q-cr $'a\rb'
name_case q-ctrl-a $'a\001b'
name_case q-del $'a\177b'
name_case q-esc $'a\033b'
name_case q-nonutf8 $'a\377b'
name_case q-utf8-accent $'a\303\351b'
name_case q-backslash 'a\\b'
name_case q-leading-newline $'\nabc'
name_case q-only-newline $'\n'
name_case q-trailing-newline $'abc\n'
name_case q-two-escapes $'a\n\tb'
name_case q-only-two-escapes $'\n\t'
name_case q-esc-print-esc $'\nabc\t'
name_case q-print-esc-print-esc-print $'a\nb\tc'
name_case q-bs-print $'\\abc'
name_case q-bs-only '\\'
# Names that mix a single quote with non-printable bytes: these exercise the
# double-quote rule and the '\\'' escape at the same time.
# '#' and '~' allow the "..." form only at the very start of the name.
name_case q-form-23-first $'#\'b'
name_case q-form-7e-first $'~\'b'
name_case q-form-hash-tilde $'#a~\'b'
name_case q-form-21 $'a!\'b'
name_case q-form-22 $'a"\'b'
name_case q-form-23 $'a#\'b'
name_case q-form-24 $'a\$\'b'
name_case q-form-26 $'a&\'b'
name_case q-form-28 $'a(\'b'
name_case q-form-29 $'a)\'b'
name_case q-form-2a $'a*\'b'
name_case q-form-3b $'a;\'b'
name_case q-form-3c $'a<\'b'
name_case q-form-3d $'a=\'b'
name_case q-form-3e $'a>\'b'
name_case q-form-3f $'a?\'b'
name_case q-form-5b $'a[\'b'
name_case q-form-5c $'a\\\'b'
name_case q-form-5e $'a^\'b'
name_case q-form-60 $'a\`\'b'
name_case q-form-7b $'a{\'b'
name_case q-form-7c $'a|\'b'
name_case q-form-7e $'a~\'b'
# State-machine cases: a quote adjacent to a non-printable byte makes rm close
# the single-quoted segment, write \' outside it and reopen it. Derived from a
# brute-force probe of rm 9.11 over the alphabet {a, ', ", \, \001}.
name_case q-esc-aft-quote $'a\001\'b'
name_case q-esc-bef-quote $'\\\001\'b'
name_case q-lead-quote-ctrl $'\'\001a'
name_case q-trail-quote-ctrl $'\001a\'b'
name_case q-two-quotes-ctrl $'a\001\'\'b'
name_case q-quote-bs-ctrl $'\001\\\'b'
name_case q-quote-dq-ctrl $'\'\001"b'
name_case q-only-quote-ctrl $'\001\'\'\'b'

# Positive controls: these keep the "..." form.
name_case q-form-ok-20 $'a \'b'
name_case q-form-ok-25 $'a%\'b'
name_case q-form-ok-2b $'a+\'b'
name_case q-form-ok-2c $'a,\'b'
name_case q-form-ok-2d $'a-\'b'
name_case q-form-ok-2e $'a.\'b'
name_case q-form-ok-3a $'a:\'b'
name_case q-form-ok-40 $'a@\'b'
name_case q-form-ok-5d $'a]\'b'
name_case q-form-ok-5f $'a_\'b'
name_case q-single-newline $'a\'\nb'
name_case q-single-ctrl $'\001\'b'
name_case q-single-backslash $'a\'\\b'
name_case q-backtick-newline $'a`b\nc'
name_case q-dollar-newline $'a$b\nc'
name_case q-bang-newline $'a!b\nc'
name_case q-double-newline $'a"b\nc'
name_case q-bs-newline $'a\\\nb'
name_case q-dash-start '-x'
# A file name is at most 255 bytes on ext4/tmpfs, so the longest operand that
# can exist is 255 bytes; that is the case that overflows the trash name limit
# (FR-31).
name_case q-long-255 "$(printf 'x%.0s' $(seq 1 255))"
name_case q-long-254 "$(printf 'x%.0s' $(seq 1 254))"

# ------------------------------------------------------- types and prompts ---
run_case symlink-dangling-v 'ln -s no-target sl' -v sl
run_case r-symlink-to-dir 'mkdir d; touch d/f; ln -s d ld' -v -r ld
run_case fifo-i 'mkfifo p' -i p
run_case empty-file-i 'touch f' -i f
run_case regular-file-i 'printf x >f' -i f
run_case dir-i-r 'mkdir -p d/sub' -i -r d
run_case once-four 'touch a1 a2 a3 a4' -I a1 a2 a3 a4
run_case once-one 'touch a1' -I a1
run_case once-recursive 'mkdir -p r/a' -I -r r
run_case interactive-always-decline 'touch f' --interactive=yes f
run_case write-protected-tty 'touch f; chmod 444 f' ---presume-input-tty f
run_case write-protected-no-tty 'touch f; chmod 444 f' f

if [ "$have_python3" = 1 ]; then
	run_case socket-i 'python3 -c "import socket;s=socket.socket(socket.AF_UNIX);s.bind(\"sock\")"' -i sock
else
	echo "skip  socket-i (python3 missing)"
	skipped=$((skipped + 1))
fi

echo "baseline: $recorded case(s) in ${out#"$root"/}, $skipped skipped (rm: $prog_version)"
