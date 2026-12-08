package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// The questions of FR-12 and FR-13. One operand, one question at most, and the answer
// decides whether the move of move.go happens.
//
// The two channels of a question are never the same stream: the question goes to
// stderr and the answer comes from stdin, exactly as rm does it. That split is what
// makes `trash -i f 2>/dev/null` still read the answer and `trash -i f > out` still
// show the question.

// errDeclined is the answer "no". It is its own outcome rather than an error because
// FR-13 defines it as one: the object stays where it was, and the refusal does not make
// the exit code report a failure. Having a value to compare against is also what keeps
// it apart from a refusal of this build — a check that rejects an operand is an error
// and exits 1, an answer of "no" exits 0.
var errDeclined = errors.New("the user said no")

// prompter holds what a question needs. It is built once per run: the answers are read
// through one bufio.Reader, so a user who typed "y" for two operands spends it on the
// first one and the second question reads the next line (or EOF, which is also "no").
type prompter struct {
	in     *bufio.Reader // the answers, one line per question
	stderr io.Writer     // the questions
	tty    bool          // whether stdin is a terminal, for the FR-13 question
	o      *options      // the mode asked for by -i/-f, and -r for the wording
	// stop is closed when the run has been told to stop (FR-37). nil means nothing will
	// interrupt the wait, which is what a run without a signal handler wants. A mode that
	// sets it must also set runState.stopped: the refusal has to reach the exit code as
	// 130, and without the second half it reads as "the user said no" and exits 0.
	stop <-chan struct{}
}

func newPrompter(o *options, stdin io.Reader, stderr io.Writer) *prompter {
	if stdin == nil {
		// Nothing to read from means nobody can answer, which is the answer an EOF
		// gives as well: every question is declined.
		stdin = eofReader{}
	}
	return &prompter{
		in:     bufio.NewReader(stdin),
		stderr: stderr,
		// FR-13 asks only for a write-protected object, and only where an answer could
		// arrive. FR-58 forges the second half of that for the tests which have no
		// terminal to hand out: `---presume-input-tty` answers this one question about
		// stdin and nothing else, so it belongs here rather than in the mode logic.
		tty: stdinIsTTY(stdin) || o.presumeInputTTY,
		o:   o,
	}
}

// eofReader stands in for a missing stdin.
type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.EOF }

// stdinIsTTY answers the TTY half of FR-13 with the call isatty(3) itself is built on
// (see isTerminal). A stream that is not a descriptor at all — a string in a test, a
// closed pipe — is not a terminal, so a question nobody could answer is never asked.
//
// This is the only question the program asks about stdin, and ---presume-input-tty of
// FR-58 forges exactly this answer: newPrompter takes the disjunction of this probe and
// the option. It is a declaration about one answer, not a claim that the descriptor is a
// terminal, so isTerminal stays the unforgeable probe it is.
func stdinIsTTY(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	return ok && isTerminal(int(f.Fd()))
}

// canWriteAnyFile is root's exemption from the write-protected question (FR-13, and
// coreutils lib/can-write-any-file.c). root is still asked everything `-i` asks: the
// exemption is about "you cannot write this", and for root that is never true.
func canWriteAnyFile() bool { return os.Geteuid() == 0 }

// writeProtected is the object half of the one question FR-13 asks outside `-i`: can
// the caller write this object? The answer comes from faccessat with AT_EACCESS|W_OK,
// the same call coreutils src/remove.c makes, asked of the descriptor the checks
// already hold, so the object judged is the object that was checked (NFR-3).
//
// It is a question and not a verdict: moving an object never needs write permission on
// the object itself, which is why an unwritable file is normally trashed without a word.
//
// It also feeds the *wording* of a question `-i` has already decided to ask: rm prints
// "remove write-protected regular file" under -i too, and not only in the terminal case
// (remove.c:212-218 runs the test whenever asking is possible at all).
func writeProtected(ref *operandRef) bool {
	// A symbolic link is never write-protected: what W_OK would report are the
	// permissions of the target, and the object being moved is the link
	// (remove.c:223, `dirent_type != DT_LNK`).
	if ref.st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return false
	}
	// Only EACCES means "write-protected"; see countsAsWriteProtected.
	return protectedFrom(canWriteAnyFile(), faccessWritable(ref.dirFD, ref.name))
}

// protectedFrom is the decision both halves of FR-13 make, with the two facts it depends on as
// arguments: whether the caller is root, and what W_OK answered. It exists because the root
// half cannot be reached on a machine where root can write everything — the gate container and
// an ordinary host both answer W_OK to root on any file, so a test of `writeProtected` would
// pass with the exemption deleted — while the rule "root is never told a file is protected"
// still has to be pinned somewhere. As a function of two values it is a table.
func protectedFrom(root bool, accessErr error) bool {
	if root {
		return false
	}
	return countsAsWriteProtected(accessErr)
}

// countsAsWriteProtected is the errno half of FR-13. It is a function rather than a
// condition inside writeProtected so that the rule — EACCES yes, every other errno no —
// has a test that fails when it is widened: the alternative way to reach this decision,
// a file on a read-only filesystem, cannot be produced in a test without root.
//
// Treating any errno as "write-protected" would ask the user about an object whose
// permissions are unknown; leaving it alone reports the same failure through the move,
// with FR-6's message shape and exit code, which is what FR-13 asks for.
func countsAsWriteProtected(err error) bool {
	return errors.Is(err, syscall.EACCES)
}

// ask decides whether the user is asked about this operand at all, and asks. It reports
// whether the move may go ahead; true also covers "there was nothing to ask".
func (p *prompter) ask(ref *operandRef) (bool, error) {
	switch p.o.interactive {
	case interactiveNever:
		// -f: nothing is asked, whatever the object is (FR-8, FR-13).
		return true, nil
	case interactiveAlways:
		// -i asks about every operand, terminal or not: in remove.c the TTY test
		// guards only the write-protected question, while RMI_ALWAYS asks outright.
		// A question that cannot be printed is not an answer, so the write error is
		// returned rather than swallowed: the operand then counts as an error, which is
		// honest about a run that could not ask what it meant to ask.
		return p.question(promptText(ref, p.o, writeProtected(ref)))
	}
	// interactiveDefault, and what -I does per operand until stage 2 adds its
	// one-time question: ask about a write-protected object, and only where an answer
	// could arrive. Asking a run with no terminal "may I remove this?" and then reading
	// EOF is how an interactive option would silently do nothing.
	if !writeProtected(ref) || !p.tty {
		return true, nil
	}
	return p.question(promptText(ref, p.o, true))
}

// askOnce is the single question `-I` and `--interactive=once` ask before any operand is
// touched (FR-14). The condition for asking it — asked at all — belongs to the caller and
// is FR-14's own words: recursive removal, or more than three operands. This function is
// the question, asked once, and the answer read the same way every other answer is read.
//
// Unlike the write-protected question this one is not gated on a terminal: rm prints it and
// then reads the answer from stdin whatever stdin is (measured, and the corpus records it:
// `once-four` with stdin /dev/null shows the question and leaves the files alone). So a
// run with no terminal gets the question and declines it on EOF, which is FR-13's answer
// for a question that could not be answered — and it is why the refusal exits 0 rather than
// failing: nothing was wrong with the run, the user just did not say yes.
func (p *prompter) askOnce(count int, recursive bool) (bool, error) {
	return p.question(onceQuestion(count, recursive))
}

// onceQuestion is the wording of FR-12 for that question: `remove N arguments? `, with
// ` recursively` when `-r` is in effect. The count decides the ending — rm has no `(s)`
// placeholder, it prints the plural forms the number selects (rev.18, and the corpus cases
// `once-four` and `once-recursive` are exactly the two shapes this has to get right).
func onceQuestion(count int, recursive bool) string {
	text := fmt.Sprintf("remove %d argument", count)
	if count != 1 {
		text += "s"
	}
	if recursive {
		text += " recursively"
	}
	return text
}

// question prints the question and reads the answer.
func (p *prompter) question(text string) (bool, error) {
	// FR-12: the question goes to stderr and ends without a newline, because the
	// answer is typed on the same line. diagf always appends a newline, so this is the
	// one message of the program that is not written by it.
	if _, err := fmt.Fprintf(p.stderr, "%s: %s? ", progName, text); err != nil {
		return false, err
	}
	return p.answer(), nil
}

// answer waits for the line a question is answered with.
//
// The wait is handed to a goroutine when the run catches signals, because reading stdin
// blocks and a caught signal does not interrupt a blocked read by itself. Without that,
// Ctrl-C at a question did nothing at all and an answer typed afterwards moved the
// operand; rm dies at the prompt instead (measured 2026-11-28: rm exits with -2 right
// away, this build hung and then moved the file).
//
// After a signal the goroutine is left reading a stdin nobody is typing into. That is
// deliberate: the run ends with 130 immediately afterwards (FR-37), and there is no
// second question to race this reader against.
//
// The two channels can be ready at the same instant — the answer was already buffered
// when the signal arrived — and select then picks at random. consent below is what
// settles that case: an answer is refused once the run has been told to stop. The
// guarantee is about the signal the program has observed: between the kernel delivering
// SIGINT and watch closing fire there is a scheduling window nothing in userspace can
// close, so an answer arriving inside it is still accepted. A signal that arrives after
// an accepted answer is a different fact (the question was answered): the loop stops
// between operands, and the rename already made stays.
func (p *prompter) answer() bool {
	if p.stop == nil {
		return yesno(p.in)
	}
	lines := make(chan string, 1)
	go func() { lines <- readAnswerLine(p.in) }()
	select {
	case line := <-lines:
		return p.consent(line)
	case <-p.stop:
		// A signal is not consent: the question was not answered, so nothing moves.
		return false
	}
}

// consent turns a line read from stdin into the answer of FR-12 — unless the run was
// told to stop in the meantime. It is a function rather than a condition inside answer
// for the reason countsAsWriteProtected is one: the rule then has a test that does not
// depend on which arm select picks. When both are ready select chooses at random, and
// without this check half of such runs move the object and then exit 130 (FR-37).
func (p *prompter) consent(line string) bool {
	select {
	case <-p.stop:
		return false
	default:
	}
	return yesnoLine(line)
}

// readAnswerLine reads the one line a question is answered with. The error is not the
// caller's business: a line that ends at EOF is still the answer, and a failed read
// leaves nothing here to answer with.
func readAnswerLine(in *bufio.Reader) string {
	line, _ := in.ReadString('\n')
	return line
}

// yesno reads one line and answers by its first byte (A-3, which is gnulib's yesno as
// rm uses it). Measured against rm 9.11 the rules are these, and only these:
//
//	y, Y, yes, YES, ytrash        -> yes   (the first byte alone decides)
//	y with no newline             -> yes   (the line ends at EOF)
//	n, " y", "\ty", "", EOF       -> no    (leading blanks are not skipped)
//
// One line is consumed per question: with two operands and the answer "y\nn\n" the
// second one is asked and declined.
func yesno(in *bufio.Reader) bool {
	return yesnoLine(readAnswerLine(in))
}

// yesnoLine is the same answer read from the line that was already taken from stdin.
func yesnoLine(line string) bool {
	if line == "" {
		// Nothing was typed before the stream ended, and EOF is not consent.
		return false
	}
	return line[0] == 'y' || line[0] == 'Y'
}

// promptText builds the wording of FR-12: "<verb> <object>", where the object is
// "[write-protected ]<type> '<arg>'".
//
// The words are rm's, kept although A-2 would allow "move ... to trash": AC-3 compares
// this text with the oracle byte for byte. They are also not the words the journal uses
// for its type field (objectTypeName), so this needs its own naming function.
func promptText(ref *operandRef, o *options, protected bool) string {
	name := quoteName(ref.arg)
	if ref.st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		// FR-12 gives a directory the "descend into" wording for -r, and that is the
		// wording this engine can honestly use: one rename carries the contents along,
		// and whether there is anything in them is a fact -r deliberately never reads
		// (FR-35, and AC-15 counts its getdents). rm prints "remove directory" for an
		// empty directory because it looks first; matching that would mean reading the
		// directory only on the interactive path, where the answer does not depend on
		// the difference. Recorded as X-15.
		if o.recursive {
			if protected {
				return fmt.Sprintf("descend into write-protected directory %s", name)
			}
			return fmt.Sprintf("descend into directory %s", name)
		}
		// -d reaches a directory only when it is empty (FR-9 proved it before this
		// point), so the question there is about the directory itself.
		if protected {
			return fmt.Sprintf("remove write-protected directory %s", name)
		}
		return fmt.Sprintf("remove directory %s", name)
	}
	if protected {
		return fmt.Sprintf("remove write-protected %s %s", promptTypeName(&ref.st), name)
	}
	return fmt.Sprintf("remove %s %s", promptTypeName(&ref.st), name)
}

// promptTypeName is rm's file_type (coreutils src/remove.c): the words a question uses
// for the kind of object it is about. The set is closed the same way objectTypeName's
// is, and for the same reason — a mode that maps to nothing must not be called
// something it is not, which is what "special file" is for.
func promptTypeName(st *syscall.Stat_t) string {
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		return "symbolic link"
	case syscall.S_IFDIR:
		return "directory"
	case syscall.S_IFCHR:
		return "character special file"
	case syscall.S_IFBLK:
		return "block special file"
	case syscall.S_IFIFO:
		return "fifo"
	case syscall.S_IFSOCK:
		return "socket"
	case syscall.S_IFREG:
		// rm distinguishes an empty regular file from a non-empty one; nothing else
		// has a size worth asking about here.
		if st.Size == 0 {
			return "regular empty file"
		}
		return "regular file"
	}
	return "special file"
}
