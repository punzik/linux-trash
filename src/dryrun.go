package main

// --dry-run (FR-38): the plan of a move, reported instead of performed.
//
// The engine keeps this in its own file on purpose. A dry run shares everything the real
// run does - classification, the checks, the questions, the name scheme - and must share
// nothing with the two writes of a move: the journal and the rename. Living in a separate
// function on the other side of that line makes the promise structural rather than
// conditional: no path through this file opens the index or renames anything, so a build
// that lost the dry-run branch has to reach moveToBasket to write, and AC-25 catches it
// there - while an `if dryRun` buried inside the write loop would be one inverted
// condition away from deleting the promise.

import (
	"fmt"
	"syscall"
)

// planOperand picks the name the real run would have claimed, prints it and returns the
// path the operand would end up at. It changes nothing on disk, which is the property
// AC-25 measures.
func (s *runState) planOperand(ref *operandRef, b *runBasket) (string, error) {
	base, err := trashName(ref.name, s.stamp, b.nameMax)
	if err != nil {
		return "", fmt.Errorf("%s: %w", quoteName(ref.arg), err)
	}
	// The probe is the real one: planning a name an existing basket already holds would
	// report a move that cannot happen. What is missing compared to moveToBasket is
	// everything after the probe - the staged record and the rename - and one thing more:
	// a name this run planned for an earlier operand is taken too, because the real run
	// would have put that operand there. Without it two operands of one invocation carry
	// the same plan while the move would suffix the second (FR-31, FR-38).
	for n := 0; ; n++ {
		name, ok := collisionName(base, n, b.nameMax)
		if !ok {
			return "", &operandError{arg: ref.arg,
				reason: fmt.Sprintf("no free name left in %s", quoteName(b.dirs.uidPath))}
		}
		if b.claimed[name] {
			continue
		}
		if !b.dirs.absent {
			switch _, err := fstatAt(b.dirs.uidFD, name); {
			case err == nil:
				continue
			case errnoOf(err) != syscall.ENOENT:
				return "", &operandError{arg: ref.arg, errno: errnoOf(err)}
			}
		}
		return s.reportPlan(ref, b, name), nil
	}
}

// reportPlan prints the line FR-38 promises and returns the planned path. The line goes
// to stderr like every other diagnostic (FR-6), and it names the operand as the user
// wrote it rather than as the checks resolved it: the line is meant to be read against
// the argument list.
func (s *runState) reportPlan(ref *operandRef, b *runBasket, name string) string {
	if b.claimed == nil {
		b.claimed = map[string]bool{}
	}
	b.claimed[name] = true
	dst := joinOperandPath(b.dirs.uidPath, name)
	diagf(s.stderr, "(dry-run) %s -> %s", quoteName(ref.arg), quoteName(dst))
	return dst
}
