# bash completion for trash (linux-trash).
#
# The parser's option table is the single source of truth: src/completions_test.go
# drives this function with a fake COMP_WORDS and fails when an option of the table is
# not offered, or when an option the current mode rejects is offered (FR-59).
#
# Values are written with '=', because the parser accepts no separated form:
# `--state=missing`, not `--state missing`.

_trash()
{
	local cur mode word prefix value entry
	local -a opts
	local end_of_options=

	COMPREPLY=()
	cur=${COMP_WORDS[COMP_CWORD]}

	mode=remove
	for word in "${COMP_WORDS[@]:1:COMP_CWORD-1}"; do
		if [ -n "$end_of_options" ]; then
			continue
		fi
		case $word in
		--)
			end_of_options=1
			;;
		--list) mode=list ;;
		--restore|--restore=*) mode=restore ;;
		--purge) mode=purge ;;
		--fsck) mode=fsck ;;
		--init) mode=init ;;
		esac
	done

	# The option surface of each mode is the rule of FR-2b, not a copy of the
	# whole table: a mode rejects the removal options and the selectors of the
	# other modes. The mode selectors themselves are offered while no mode is
	# chosen yet, and the chosen one stays offered.
	case $mode in
	list)
		opts=(--list --all --all-fs --fs --state --json)
		;;
	restore)
		opts=(--restore --all --path --to -f --force)
		;;
	purge)
		opts=(--purge --all --older-than -f --force)
		;;
	fsck)
		opts=(--fsck --compact)
		;;
	init)
		opts=(--init -f --force -v --verbose)
		;;
	*)
		opts=(-f -i -I -r -R -d -v
			--force --interactive --recursive --dir --verbose
			--one-file-system
			--dry-run --allow-mounted-subtrees --fail-fast
			--list --restore --purge --fsck --init)
		;;
	esac
	opts+=(--preserve-root --no-preserve-root --help --version)

	if [ -z "$end_of_options" ]; then
		case $cur in
		--preserve-root=*)
			COMPREPLY=($(compgen -W '--preserve-root=all' -- "$cur"))
			return 0
			;;
		--interactive=*)
			# --interactive belongs to the removal mode; with a mode option on the
			# line the parser refuses the combination (FR-2b), so offering a value
			# would invite a command line that cannot run.
			if [ "$mode" = remove ]; then
				COMPREPLY=($(compgen -W '--interactive=never --interactive=no --interactive=none --interactive=once --interactive=always --interactive=yes' -- "$cur"))
			fi
			return 0
			;;
		--state=*)
			if [ "$mode" = list ]; then
				COMPREPLY=($(compgen -W '--state=staged --state=trashed --state=restored --state=purged --state=missing --state=error --state=orphan' -- "$cur"))
			fi
			return 0
			;;
		--fs=*)
			if [ "$mode" = list ]; then
				prefix=${cur%%=*}
				value=${cur#*=}
				while IFS= read -r entry; do
					COMPREPLY+=("$prefix=$entry")
				done < <(compgen -f -- "$value")
			fi
			return 0
			;;
		--path=*)
			if [ "$mode" = restore ]; then
				prefix=${cur%%=*}
				value=${cur#*=}
				while IFS= read -r entry; do
					COMPREPLY+=("$prefix=$entry")
				done < <(compgen -f -- "$value")
			fi
			return 0
			;;
		--to=*)
			if [ "$mode" = restore ]; then
				prefix=${cur%%=*}
				value=${cur#*=}
				while IFS= read -r entry; do
					COMPREPLY+=("$prefix=$entry")
				done < <(compgen -d -- "$value")
			fi
			return 0
			;;
		--restore=*|--older-than=*)
			# An id and a duration have no static list to offer. The empty
			# answer keeps bash from falling back to file names, which are
			# never what these two values are.
			return 0
			;;
		-*)
			COMPREPLY=($(compgen -W "${opts[*]}" -- "$cur"))
			return 0
			;;
		esac
	fi

	# Operands: a removal operand and a --restore source path are names under the
	# current directory, and an --init operand is a directory. --list, --purge and
	# --fsck take an id or a recorded filter that no filename completion can
	# produce, so they get an empty answer rather than names the parser would
	# match to nothing.
	case $mode in
	remove|restore)
		mapfile -t COMPREPLY < <(compgen -f -- "$cur")
		;;
	init)
		mapfile -t COMPREPLY < <(compgen -d -- "$cur")
		;;
	esac
	return 0
}

complete -o filenames -F _trash trash
