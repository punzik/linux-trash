package main

// implementedOptions is the list of options whose behaviour this build acts on. It lives in
// a file of its own for one structural reason: every substage adds to it, and NFR-9 counts
// lines per file. cli.go reached the limit when 3c added --purge and --older-than, and the
// answer the limit test itself gives is a split rather than a trim of somebody's prose —
// 3d (--fsck --compact) and 3e (--init) will add here too.
//
// Everything else that parses is recorded and then reported as not implemented: the rule
// that decides it is the same one the removal path follows (FR-30, NFR-4), because an
// option that is accepted but ignored changes what the user believes the run did.
//
// The name says what the list means, not which stage wrote it: `-i` came from stage 1 and
// `--interactive` from stage 2, and the question they decide is the same one --help and
// the parity harness ask of every entry — does this option do anything yet?
var implementedOptions = map[string]bool{
	"-f":                       true,
	"-i":                       true, // FR-13, the questions of 1c3
	"-I":                       true, // FR-14, the one-time question of 2c
	"--interactive":            true, // FR-3, FR-13, the WHEN values of 2c
	"-r":                       true,
	"-d":                       true,
	"-v":                       true,
	"--fail-fast":              true, // FR-36, the loop stops on the first error
	"--one-file-system":        true, // FR-15
	"--preserve-root":          true, // FR-4, the failsafe pair and the =all refusal
	"--no-preserve-root":       true, // FR-4, D-13: parsed and deliberately without effect
	"--allow-mounted-subtrees": true, // FR-29
	"--list":                   true, // FR-50, the basket listing of 3a
	"--restore":                true, // FR-52, the basket restore of 3b
	"--purge":                  true, // FR-55, the basket deletion of 3c
	"--fsck":                   true, // FR-56, the basket check of 3d
	"--compact":                true, // FR-45, the journal compaction of 3d
	"--init":                   true, // FR-57, the basket preparation of 3e
	"--older-than":             true, // FR-55, which recorded ages --purge takes
	"--path":                   true, // FR-52, which recorded source path to restore
	"--to":                     true, // FR-53, the directory to restore into
	"--all":                    true, // FR-2c, FR-50: widens --list to the whole basket
	"--all-fs":                 true, // FR-60: the baskets of every filesystem
	"--fs":                     true, // FR-50, whose filesystem's basket to list
	"--state":                  true, // FR-50, the state filter of --list
	"--json":                   true, // FR-50, JSONL out of --list
	"--dry-run":                true, // FR-38, the read-only plan of 2e
	"---presume-input-tty":     true, // FR-58, hidden; forges only the terminal answer
}
