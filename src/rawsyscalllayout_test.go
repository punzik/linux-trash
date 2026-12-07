package main

import (
	"fmt"
	"strings"
	"testing"
)

// The audited argument layout of every syscall number the program is allowed to issue
// through a raw call. A closed list of numbers is not enough: a permitted number whose
// arguments nobody reads is a call no rule can inspect, which is how SYS_OPEN and
// SYS_CREAT stayed green after R5-1 (R8-2), and how a wrong position for renameat2 hid
// behind a rule that was looking at the wrong argument. The layout also names the
// *vocabulary* of the flag word, because the same bit means O_WRONLY when opening and
// RENAME_NOREPLACE when renaming (R9-1).

// allowedSyscallNumbers is the reviewed set of syscall numbers the program may
// issue. It is deliberately a list a reviewer has to extend: stage 3 adds unlinkat
// for --purge, and that addition belongs in a reviewed diff (AC-24).

var allowedSyscallNumbers = map[string]bool{
	"syscall.SYS_OPENAT":  true,
	"syscall.SYS_MKDIRAT": true,
	"sysFstatAt":          true, // newfstatat / fstatat, per architecture
	"sysRenameat2":        true, // with RENAME_NOREPLACE (FR-30) and, once, with the literal 0 for the compaction swap (FR-45, D3-35); checked in syscalldiscipline_test.go
	// The one ioctl of the program: TCGETS, which is what isatty(3) is. It joins the
	// list because a raw call with a number nobody reviewed is invisible to every rule
	// here (AC-24), not because it can change anything: see isTerminal.
	"syscall.SYS_IOCTL": true,
	// The destructive half of 3c: unlinkat(2) relative to a descriptor the program holds.
	// It joins the list for the same reason as the ioctl — an unaudited number is invisible
	// to every rule here — and what makes it allowed is the flag word, which the audit
	// below names a position for and checkUnlinkFlags in this file reads.
	"syscall.SYS_UNLINKAT": true,
}

// rawSyscallLayout is what the guard knows about the argument layout of one syscall
// number reachable through a raw call.
type rawSyscallLayout struct {
	// flagsArg is the index of the flag word in the *call* (so argument 0, the number
	// itself, shifts everything by one), or -1 when the call carries no flag word.
	flagsArg int
	// kind names the vocabulary of that flag word, and it is not a detail: the bit
	// that means O_WRONLY when opening is the bit that means RENAME_NOREPLACE when
	// renaming, so reading one vocabulary with the other's rule produces either a
	// false alarm or silence. "open" is checked by the flags rule, "rename" by the
	// no-replace rule, "" only when there is no flag word at all.
	kind string
	// why records why -1 is safe: the call cannot overwrite anything that exists.
	why string
	// requestArg is the index, in the *call*, of the word that selects which operation
	// the number performs, or -1 when the call has none. For ioctl this is not a flag
	// word but a request: TCGETS reads the terminal and TCSETS writes it, and the two
	// share one syscall number. Without this field an audited number would say "the
	// arguments were reviewed" while the one argument that picks the operation was read
	// by nobody, which is R8-2 again one level down.
	requestArg int
	// request is the constant that word is allowed to denote, and requestWhy says what
	// that constant is. Only the number named in ioctlRequestNumber has a rule that
	// reads a request word.
	request    string
	requestWhy string
}

// rawSyscallLayouts must cover every number in allowedSyscallNumbers. That is the
// point: an allow-listed number with no audited layout is a call whose arguments no
// rule reads, and adding a number without a layout is how R8-2 came about — the
// list was closed, the layout was not.
var rawSyscallLayouts = map[string]rawSyscallLayout{
	// Syscall6(nr, dirfd, path, flags, mode, _, _)
	"syscall.SYS_OPENAT": {flagsArg: 3, kind: "open", requestArg: -1},
	// Syscall6(nr, olddirfd, oldpath, newdirfd, newpath, flags, _): the flag word is
	// the sixth argument, not the fourth, and its bits mean RENAME_*, not O_* (the
	// engine's own call is what proved the earlier position wrong).
	"sysRenameat2": {flagsArg: 5, kind: "rename", requestArg: -1},
	// mkdirat(dirfd, path, mode): no flag word; a directory is created or the call
	// fails with EEXIST, it never replaces anything.
	"syscall.SYS_MKDIRAT": {flagsArg: -1, kind: "", why: "mode only; EEXIST on an existing name", requestArg: -1},
	// fstatat(dirfd, path, statbuf, flags): reads, and the flags are query flags
	// (AT_SYMLINK_NOFOLLOW), not access modes.
	"sysFstatAt": {flagsArg: -1, kind: "", why: "a read; its flags are query flags", requestArg: -1},
	// Syscall(nr, dirfd, path, flags): the flag word is the fourth argument of the call and
	// it picks the operation — 0 removes a name, AT_REMOVEDIR removes an empty directory.
	// One number, two operations, so the vocabulary is named and a rule has to read it, the
	// way the open and rename words are (R9-1).
	"syscall.SYS_UNLINKAT": {flagsArg: 3, kind: "unlink", requestArg: -1},
	// ioctl(fd, request, argpointer): the request word is the whole meaning of the
	// call. The program issues TCGETS and nothing else, and TCGETS copies the terminal's
	// own settings into a buffer the caller owns — it cannot touch a file.
	"syscall.SYS_IOCTL": {
		flagsArg:   -1,
		kind:       "",
		why:        "no flag word; the third argument is a pointer, not a mode",
		requestArg: 2,
		request:    "tcgetsRequest",
		requestWhy: "TCGETS reads terminal attributes, which is what isatty(3) does; the requests that write (TCSETS, TCFLSH, TIOCSTI) are not this number",
	},
}

// ioctlRequestNumber is the one syscall number whose request word a rule reads. The
// layout above and the rule in syscalldiscipline_test.go have to agree on it: an audit
// that names a position no rule looks at is how R8-2 and R11-1 were both produced.
const ioctlRequestNumber = "syscall.SYS_IOCTL"

// rawSyscallLayoutsCrossCheck reports numbers that are on the allow-list but have no
// audited layout, and layouts whose number is not on the list (a stale audit). The two
// maps are arguments rather than globals so that a test can hand it a broken pair: with
// globals the check could only ever be observed working on the correct data, which is
// how an emptied allow-list stayed green (R10-2).
func rawSyscallLayoutsCrossCheck(allowed map[string]bool,
	layouts map[string]rawSyscallLayout) []string {
	var problems []string
	if len(allowed) != len(layouts) {
		problems = append(problems, fmt.Sprintf(
			"the allow-list has %d syscall numbers and the layout audit has %d, so one of them "+
				"was edited without the other", len(allowed), len(layouts)))
	}
	if layout, ok := layouts["sysRenameat2"]; ok && (layout.kind != "rename" || layout.flagsArg < 0) {
		problems = append(problems, "sysRenameat2 must be audited as carrying a rename-style flag "+
			"word: the only rule that allows the call checks that word, so a layout without one "+
			"leaves the no-replace requirement unenforced (R11-1)")
	}
	for nr := range layouts {
		if !allowed[nr] {
			problems = append(problems, fmt.Sprintf(
				"rawSyscallLayouts audits %s, which the allow-list no longer permits; the audit is "+
					"covering nothing", nr))
		}
	}
	for nr := range allowed {
		layout, known := layouts[nr]
		if !known {
			problems = append(problems, fmt.Sprintf(
				"%s is allowed as a raw syscall number but rawSyscallLayouts says nothing about its "+
					"arguments, so no rule reads them (R8-2)", nr))
			continue
		}
		// A request word is a second kind of argument that decides what the call does,
		// and it is audited the same way: an audit that declares a position no rule
		// reads, or a rule that reads a position the audit does not declare, is the
		// failure R11-1 was about.
		if layout.requestArg >= 0 {
			if nr != ioctlRequestNumber {
				problems = append(problems, fmt.Sprintf(
					"%s is declared to carry a request word at argument %d, but only %s has a rule "+
						"that reads one", nr, layout.requestArg, ioctlRequestNumber))
			}
			if layout.request == "" {
				problems = append(problems, fmt.Sprintf(
					"%s declares a request word at argument %d without naming the constant it must "+
						"denote, so nothing constrains which operation runs", nr, layout.requestArg))
			}
			if layout.requestWhy == "" {
				problems = append(problems, fmt.Sprintf(
					"%s names the request %s without saying why that operation is safe", nr, layout.request))
			}
		} else if layout.request != "" || layout.requestWhy != "" {
			problems = append(problems, fmt.Sprintf(
				"%s names a request (%s) for a call the audit says has no request word; the audit "+
					"describes a call that is not the one being issued", nr, layout.request))
		}
		if layout.flagsArg < 0 {
			if layout.why == "" {
				problems = append(problems, fmt.Sprintf(
					"%s is declared to have no flag word without saying why that is safe", nr))
			}
			if layout.kind != "" {
				problems = append(problems, fmt.Sprintf(
					"%s names a flag vocabulary (%s) for a call that has no flag word", nr, layout.kind))
			}
			continue
		}
		switch layout.kind {
		case "open":
			// checked by the open-flags rule
		case "rename":
			// checked by the no-replace rule; assert that rule really covers the number,
			// and that the number it guards really declares the flag word it reads
			// (R11-1: the rule read Args[5] while the table was free to say anything)
			if nr != "sysRenameat2" {
				problems = append(problems, fmt.Sprintf(
					"%s is declared as a rename-style flag word, but only sysRenameat2 has a rule "+
						"that requires RENAME_NOREPLACE", nr))
			}
		case "unlink":
			// checked by checkUnlinkFlags below; the same assertion for the same reason —
			// an audit that names a position no rule reads is R8-2 one level down.
			if nr != "syscall.SYS_UNLINKAT" {
				problems = append(problems, fmt.Sprintf(
					"%s is declared as an unlink-style flag word, but only syscall.SYS_UNLINKAT has "+
						"a rule that reads one", nr))
			}
		default:
			problems = append(problems, fmt.Sprintf(
				"%s has a flag word at argument %d with an unnamed vocabulary; each vocabulary needs "+
					"a rule that reads it (open, rename or unlink)", nr, layout.flagsArg))
		}
	}
	return problems
}

func rawSyscallLayoutViolations() []string {
	return rawSyscallLayoutsCrossCheck(allowedSyscallNumbers, rawSyscallLayouts)
}

// copySyscallLayouts clones the pair so a mutation stays inside one case.
func copySyscallLayouts() (map[string]bool, map[string]rawSyscallLayout) {
	allowed := make(map[string]bool, len(allowedSyscallNumbers))
	for k, v := range allowedSyscallNumbers {
		allowed[k] = v
	}
	layouts := make(map[string]rawSyscallLayout, len(rawSyscallLayouts))
	for k, v := range rawSyscallLayouts {
		layouts[k] = v
	}
	return allowed, layouts
}

// TestAllowedSyscallNumbersAreAudited runs the cross-check on the real pair, and on
// broken pairs: a check nobody can turn red is not a check, and an emptied allow-list
// made the loop body unreachable, so deleting the map contents kept the suite green
// (R10-2).
func TestAllowedSyscallNumbersAreAudited(t *testing.T) {
	if len(allowedSyscallNumbers) == 0 {
		t.Fatal("the allow-list of syscall numbers is empty; the engine needs openat, " +
			"mkdirat, fstatat and renameat2")
	}
	for _, v := range rawSyscallLayoutViolations() {
		t.Error(v)
	}

	for _, tc := range []struct {
		name    string
		mutate  func(allowed map[string]bool, layouts map[string]rawSyscallLayout)
		wantTag string // a number the reported problem must name
	}{
		{
			name:   "empty allow-list",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) { clear(a) },
			// Every leftover audit is named, so this case fails a cross-check whose
			// loop cannot run: the mutation that motivated R10-2 emptied this map.
			wantTag: "sysFstatAt",
		},
		{
			name: "number allowed without a layout",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				delete(l, "sysRenameat2")
			},
			wantTag: "sysRenameat2",
		},
		{
			name: "layout for a number the list dropped",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				delete(a, "sysRenameat2")
			},
			wantTag: "sysRenameat2",
		},
		{
			name: "no flag word claimed without a reason",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				l["sysFstatAt"] = rawSyscallLayout{flagsArg: -1}
			},
			wantTag: "sysFstatAt",
		},
		{
			name: "rename vocabulary on a number with no rename rule",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				l["syscall.SYS_MKDIRAT"] = rawSyscallLayout{flagsArg: 3, kind: "rename"}
			},
			wantTag: "syscall.SYS_MKDIRAT",
		},
		{
			name: "an unknown flag vocabulary",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				l["syscall.SYS_OPENAT"] = rawSyscallLayout{flagsArg: 3, kind: "mode", requestArg: -1}
			},
			wantTag: "syscall.SYS_OPENAT",
		},
		{
			name: "a request word declared for a number with no rule that reads it",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				l["syscall.SYS_MKDIRAT"] = rawSyscallLayout{
					flagsArg: -1, why: "mode only", requestArg: 2, request: "mode", requestWhy: "x",
				}
			},
			wantTag: "syscall.SYS_MKDIRAT",
		},
		{
			name: "a request word with no constant named",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				layout := l[ioctlRequestNumber]
				layout.request = ""
				l[ioctlRequestNumber] = layout
			},
			wantTag: ioctlRequestNumber,
		},
		{
			name: "a request named for a call the audit says has no request word",
			mutate: func(a map[string]bool, l map[string]rawSyscallLayout) {
				layout := l["sysFstatAt"]
				layout.request = "tcgetsRequest"
				l["sysFstatAt"] = layout
			},
			wantTag: "sysFstatAt",
		},
	} {
		allowed, layouts := copySyscallLayouts()
		tc.mutate(allowed, layouts)
		got := rawSyscallLayoutsCrossCheck(allowed, layouts)
		if len(got) == 0 {
			t.Errorf("%s: the cross-check stayed silent", tc.name)
			continue
		}
		found := false
		for _, v := range got {
			if strings.Contains(v, tc.wantTag) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: problems %v do not name %q", tc.name, got, tc.wantTag)
		}
	}
}
