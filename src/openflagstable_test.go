package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The table that says which argument of an open-style call holds the flags is the
// kind of data a rule can get wrong silently: a wrong entry reads a permission or a
// filename as an access mode, and the resulting violation is nonsense that an
// allow-list cannot honestly describe. So the table is checked against the standard
// library declarations rather than trusted (R6-1, R5-4). It lives in its own file so
// that neither file grows past the size limit of NFR-9.

// flagsTableViolations checks the position table against the standard library itself.
// Until now the table was only as good as whoever typed it: putting syscall.Creat in
// it, whose second argument is a permission and not a flag word, produced nonsense
// that no test noticed (R6-1). A parameter that holds a flag word is an int in these
// APIs; a permission is a uint32 or an io/fs.FileMode and a path or pattern is a
// string, so the declarations decide whether an entry is right.
func flagsTableViolations() []string {
	var problems []string
	// The same source importer the rest of the guard uses: the machine may have no
	// export data installed, and the guard already owns a parsed copy of the
	// dependencies.
	imp := guardImporter()
	pkgs := map[string]*types.Package{}
	lookup := func(qualified string) (*types.Signature, bool) {
		pkgName, fn, ok := strings.Cut(qualified, ".")
		if !ok {
			return nil, false
		}
		pkg, seen := pkgs[pkgName]
		if !seen {
			p, err := imp.Import(pkgName)
			if err != nil {
				problems = append(problems, fmt.Sprintf(
					"cannot read package %s to verify the open-flags table: %v", pkgName, err))
				return nil, false
			}
			pkgs[pkgName] = p
			pkg = p
		}
		obj := pkg.Scope().Lookup(fn)
		if obj == nil {
			problems = append(problems, fmt.Sprintf(
				"the open-flags table names %s, which %s does not declare on this platform",
				qualified, pkgName))
			return nil, false
		}
		sig, isFunc := obj.Type().(*types.Signature)
		if !isFunc {
			problems = append(problems, fmt.Sprintf("%s is not a function", qualified))
			return nil, false
		}
		return sig, true
	}
	// A closed set of names the table may contain. Checking only "is that parameter an
	// int" is one-directional: strconv.Itoa has an int at 0 and would be accepted, and
	// the false positive it produces can only be worked around by an allow-list entry
	// (R7-5). So the table is pinned by name here, and adding a function means changing
	// this list and the table in one reviewed diff (dev/allowlist.md is updated by hand in
	// the same diff).
	if len(openFlagsPositions) != len(openFlagsTableNames) {
		problems = append(problems, fmt.Sprintf(
			"the open-flags table has %d entries and the reviewed name list has %d, so one of them "+
				"was edited without the other", len(openFlagsPositions), len(openFlagsTableNames)))
	}
	for qualified := range openFlagsPositions {
		if !openFlagsTableNames[qualified] {
			problems = append(problems, fmt.Sprintf(
				"%s is in the open-flags table but not in the reviewed list openFlagsTableNames; "+
					"a rule that checks open flags has to be reviewed, not discovered (R7-5)", qualified))
		}
	}
	for qualified := range openFlagsTableNames {
		if _, ok := openFlagsPositions[qualified]; !ok {
			problems = append(problems, fmt.Sprintf(
				"openFlagsTableNames lists %s but the table no longer checks it; the review that "+
					"allowed it is now covering nothing", qualified))
		}
	}
	// The raw call layouts are the same problem one layer down: a number that is on
	// the allow-list without an audited argument layout is a call whose flags nobody
	// reads, which is how SYS_OPEN and SYS_CREAT stayed green after R5-1 (R8-2).
	for _, v := range rawSyscallLayoutViolations() {
		problems = append(problems, v)
	}
	for qualified, idx := range openFlagsPositions {
		sig, ok := lookup(qualified)
		if !ok {
			continue
		}
		if idx >= sig.Params().Len() {
			problems = append(problems, fmt.Sprintf(
				"the open-flags table puts flags of %s at argument %d, it has %d arguments",
				qualified, idx, sig.Params().Len()))
			continue
		}
		param := sig.Params().At(idx)
		basic, isBasic := param.Type().Underlying().(*types.Basic)
		if !isBasic || basic.Info()&types.IsInteger == 0 {
			problems = append(problems, fmt.Sprintf(
				"the open-flags table puts flags of %s at argument %d, but that parameter (%s) is %s, "+
					"a flag word is an int (R6-1)",
				qualified, idx, param.Name(), param.Type()))
			continue
		}
		if basic.Info()&types.IsUntyped == 0 && basic.Kind() != types.Int {
			problems = append(problems, fmt.Sprintf(
				"the open-flags table puts flags of %s at argument %d, but that parameter is %s, "+
					"not int; permission arguments are uint32 or FileMode", qualified, idx, param.Type()))
		}
	}
	// The other direction: functions that look like opens but carry no flag word must
	// stay out of the table, and the declarations prove they have nothing of the right
	// type to point at.
	for _, qualified := range []string{
		"os.Open", "os.Create", "os.CreateTemp", "os.NewFile", "syscall.Creat",
	} {
		sig, ok := lookup(qualified)
		if !ok {
			// A name the standard library does not declare cannot be in the table
			// either, so there is nothing to cross-check. syscall.Openat2 lives in
			// x/sys/unix, which the program does not import.
			continue
		}
		if _, listed := openFlagsPositions[qualified]; listed {
			problems = append(problems, fmt.Sprintf(
				"%s is in the open-flags table although it has no flag-word argument", qualified))
			continue
		}
		for i := 0; i < sig.Params().Len(); i++ {
			basic, isBasic := sig.Params().At(i).Type().Underlying().(*types.Basic)
			if isBasic && basic.Kind() == types.Int {
				problems = append(problems, fmt.Sprintf(
					"%s has an int at argument %d (%s); if that really is a flag word, the table needs "+
						"an entry and this test needs to be read again",
					qualified, i, sig.Params().At(i).Name()))
			}
		}
	}
	return problems
}

// TestOpenFlagsTableMatchesTheStandardLibrary is the R6-1 regression: the table that
// says which argument of an open-style call holds the flags has to agree with the
// declarations, because a wrong entry is a rule that reports nonsense and an
// allow-list that cannot honestly describe it.
func TestOpenFlagsTableMatchesTheStandardLibrary(t *testing.T) {
	if v := flagsTableViolations(); len(v) != 0 {
		for _, x := range v {
			t.Error(x)
		}
	}
}

// openFlagsTableNames is the reviewed set of functions the open-flags rule may know.
// It exists so that the table cannot grow by accident: the parameter-type check proves
// an entry is *plausible*, not that anyone read the function (R7-5).
var openFlagsTableNames = map[string]bool{
	"os.OpenFile":    true,
	"syscall.Open":   true,
	"syscall.Openat": true,
}

// openFlagsViolations checks the flags argument of an open-style call by its
// *value*, not by how it is written. A local constant "const sneakyFlag = 0o1002" is
// the same O_WRONLY|O_CREAT as the literal, and only reading the value catches it
// (R4-2). Flags that are not a compile-time constant are refused too: the rule
// cannot tell what they will do at run time, and an unreadable open is exactly what
// NFR-4 forbids. A file that legitimately needs write access (the index writer of
// stage 1b) has to appear here. The key names the file *and* the access mode it
// excuses, because a key that named only the file would switch the check off for every
// open in it, including the one nobody reviewed (R5-3). Only a computed value can be
// excused: writing the flags as a literal, or hiding them behind a run-time value, has
// to be fixed in the source and is never something an allow-list should paper over.
// The list is empty until stage 1b adds the index writer, and the test next to the
// deletion list asserts that.
var openFlagsAllowed = map[string]bool{
	// The metadata journal of FR-40/FR-42 is append-only: O_APPEND can only extend
	// the file, O_CREAT creates it on the first run, and O_NOFOLLOW keeps a replaced
	// component from pointing the writer somewhere else. There is no O_TRUNC and no
	// O_EXCL, so the journal can never lose the records it already holds. The key is
	// the one the rule printed, not one assembled by hand.
	// O_RDWR lets FR-42a read the tail without opening another inode.
	"sys_linux.go:O_APPEND|O_CREAT|O_RDWR#1": true,
	// The second destructive open is the compaction temporary file of 3d (FR-45,
	// D3-36): O_CREAT creates it, O_EXCL refuses to replace anything that is already
	// there (a leftover of an interrupted compaction is an error, not something to
	// overwrite), O_WRONLY writes it. The key is the one the rule printed: the
	// occurrence #2 because the journal open above is the first destructive open of
	// this file.
	"sys_linux.go:O_CREAT|O_EXCL|O_WRONLY#2": true,
	// Restore opens an existing journal for append without O_CREAT or O_TRUNC.
	"sys_linux.go:O_APPEND|O_RDWR#3": true,
}

// journalOpenKeys and compactOpenKeys are the reviewed sets the rule above is held to:
// every entry of openFlagsAllowed must be one of them and every one of them must be in
// the rule (TestNoDeletionCallsOutsideAllowedFiles). journalOpenKeys is the whole set of
// opens stage 1b performs with destructive flags: the journal of FR-40, appended and
// never truncated. compactOpenKeys is what 3d adds (D3-36): the temporary file of
// --fsck --compact, created by openatTemp. O_EXCL is in the set because the rule reads
// bits, not intent: it is the bit that refuses to replace anything, and a key that left
// it out would excuse the day someone drops it.
var journalOpenKeys = map[string]bool{
	"sys_linux.go:O_APPEND|O_CREAT|O_RDWR#1": true,
	"sys_linux.go:O_APPEND|O_RDWR#3":         true,
}

var compactOpenKeys = map[string]bool{
	"sys_linux.go:O_CREAT|O_EXCL|O_WRONLY#2": true,
}

// openFlagCount counts destructive opens per file while one package is checked, so
// each one gets its own key. It is passed through the walk rather than stored at
// package level: NFR-9 allows global state only in main.go, and a counter that leaks
// between two runs would make the key of a site depend on what was checked before it
// (R7-6).

func openFlagsViolations(info *types.Info, fset *token.FileSet, call *ast.CallExpr, idx int,
	openFlagCount map[string]int) ([]string, []string) {
	arg := call.Args[idx]
	pos := fset.Position(call.Pos())
	// Counted per file, not per mode: the occurrence in the key is "which destructive
	// open of this file is this", which is what a reviewer counts when they read a diff.
	if lit, ok := arg.(*ast.BasicLit); ok {
		// Reported first, even though the value is readable: the point is that a
		// reviewer of the diff must see the access mode in the source.
		return []string{fmt.Sprintf(
			"%s: open flags written as the literal %s; write them as named constants so the "+
				"rules about write and truncate access can read them (AC-24)", pos, lit.Value)}, nil
	}
	tv, ok := info.Types[arg]
	if !ok || tv.Value == nil {
		return []string{fmt.Sprintf(
			"%s: open flags are not a compile-time constant, so this check cannot tell whether "+
				"the file is opened for writing (AC-24, NFR-4)", pos)}, nil
	}
	v, _ := constant.Uint64Val(constant.ToInt(tv.Value))
	// The bits come from the kernel's fcntl.h and are the same on every Linux
	// architecture this port targets.
	const (
		oWriteOnly = 0o1
		oRDWR      = 0o2
		oCreate    = 0o100
		oExcl      = 0o200
		oTrunc     = 0o1000
		oAppend    = 0o2000
	)
	destructive := map[uint64]string{
		oWriteOnly: "O_WRONLY", oRDWR: "O_RDWR", oTrunc: "O_TRUNC",
		oAppend: "O_APPEND", oCreate: "O_CREAT", oExcl: "O_EXCL",
	}
	var names []string
	for bit, name := range destructive {
		if v&bit != 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Strings(names)
	mode := strings.Join(names, "|")
	// The occurrence number makes the key one call rather than a class of them, for
	// the same reason the deletion list has it: with the file and the mode alone, the
	// single entry written for the first destructive open in index.go would also
	// excuse every later one (R7-3).
	// Counted here, once the value is known to be destructive: the number in the key
	// means "which destructive open of this file is this", so a read-only open above it
	// does not shift it and the entry written from the document cannot be dead (R8-4).
	occurrence := 0
	if openFlagCount != nil {
		openFlagCount[filepath.Base(pos.Filename)]++
		occurrence = openFlagCount[filepath.Base(pos.Filename)]
	}
	key := fmt.Sprintf("%s:%s#%d", filepath.Base(pos.Filename), mode, occurrence)
	if openFlagsAllowed[key] {
		return nil, []string{key}
	}
	return []string{fmt.Sprintf(
		"%s: open flags evaluate to %s, which can destroy what is already in the file; "+
			"only %s in the allow-list of this test may permit it (AC-24, NFR-4)",
		pos, mode, key)}, []string{key}
}
