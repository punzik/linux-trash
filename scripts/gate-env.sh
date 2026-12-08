# Sourced by the gate and its shell helpers. This is a guard against accidentally
# running an internal command, not authentication against a privileged caller.
require_gate_container() {
	local opts
	if [ -f /.dockerenv ] &&
		opts=$(findmnt -rn -M /src -o VFS-OPTIONS) && [[ ,$opts, == *,ro,* ]] &&
		opts=$(findmnt -rn -M /scratch -o VFS-OPTIONS) && [[ ,$opts, == *,rw,* ]] &&
		opts=$(findmnt -rn -M /srv/data -o VFS-OPTIONS) && [[ ,$opts, == *,rw,* ]] &&
		[ "$PWD" = /work/trash ]; then
		return 0
	fi
	echo 'gate: internal command requires the Docker gate; use scripts/gate.sh from the checkout' >&2
	return 1
}
