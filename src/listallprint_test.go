package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The printers of FR-60 (substage 7b), as unit tests: what the human table says when a
// listing covers several filesystems, and what the JSONL stream says. They are apart from
// the enumeration tests of listall_test.go for the reason the printers are apart from the
// reading of a basket: a change here is a change of output, and the two kinds of change are
// reviewed and pinned by different tests. The end-to-end half of AC-29 lives in the tests
// that run the binary.

// listBasketOf is a basket with n objects of one byte each, at a path a test can name.
func listBasketOf(mountPoint string, n int) fsBasket {
	items := make([]listItem, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, listItem{id: fmt.Sprintf("id-%d", i), src: "/src/one.txt", size: 1, state: stateTrashed})
	}
	return fsBasket{mountPoint: mountPoint, uidPath: mountPoint + "/" + trashDirName + "/1000",
		items: items, free: 4096}
}

// TestWriteListAllTablePrintsOneBasketAsToday is FR-60's rule that a listing of one
// filesystem is the listing `--list` prints today. It is checked by comparison rather
// than by a literal: the printer of the single-filesystem case is the code that already
// ships, and a test that spelled the bytes out would keep passing when the two drift.
func TestWriteListAllTablePrintsOneBasketAsToday(t *testing.T) {
	only := listBasketOf("/srv/data", 2)
	// A filesystem with no basket of its own is skipped, so this is a listing of one.
	baskets := []fsBasket{
		{mountPoint: "/proc", uidPath: "/proc/" + trashDirName + "/1000", absent: true, free: 0},
		only,
	}

	var all bytes.Buffer
	writeListAllTable(baskets, &all)
	var one bytes.Buffer
	writeListTable(only.items, only.uidPath, only.free, &one)

	if all.String() != one.String() {
		t.Errorf("a listing of one filesystem does not match today's output:\nall:\n%s\none:\n%s", all.String(), one.String())
	}
	if strings.Contains(all.String(), "/proc") {
		t.Errorf("a filesystem with no basket of its own is named in the output:\n%s", all.String())
	}
}

// TestWriteListAllTableTotalsSeveralBaskets is the shape FR-60 fixes for several
// filesystems: one header, one line of D-19 per basket, and a total at the end. The
// negative half matters too — a total that repeated the line above it for a single
// filesystem would say the same thing twice.
func TestWriteListAllTableTotalsSeveralBaskets(t *testing.T) {
	baskets := []fsBasket{listBasketOf("/srv/data", 2), listBasketOf("/var", 3)}

	var out bytes.Buffer
	writeListAllTable(baskets, &out)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	// One header, one block per basket (its rows and its line of D-19), one total.
	if want := 1 + (2 + 1) + (3 + 1) + 1; len(lines) != want {
		t.Fatalf("printed %d lines, want %d:\n%s", len(lines), want, out.String())
	}
	if lines[0] != "ID  DATE(UTC)  TYPE  SIZE  SOURCE" {
		t.Errorf("the header is not printed once and first: %q", lines[0])
	}
	summary := 0
	for _, line := range lines[1 : len(lines)-1] {
		if strings.Contains(line, "trash: ") {
			summary++
			if summary == 1 && !strings.Contains(line, "/srv/data") {
				t.Errorf("the first line of D-19 does not name its basket: %q", line)
			}
			if summary == 2 && !strings.Contains(line, "/var") {
				t.Errorf("the second line of D-19 does not name its basket: %q", line)
			}
		}
	}
	if summary != 2 {
		t.Errorf("found %d lines of D-19, want one per basket:\n%s", summary, out.String())
	}
	want := "5 entries, 5 bytes, 2 baskets"
	if lines[len(lines)-1] != want {
		t.Errorf("the last line is %q, want %q", lines[len(lines)-1], want)
	}

	var single bytes.Buffer
	writeListAllTable([]fsBasket{listBasketOf("/srv/data", 2)}, &single)
	if strings.Contains(single.String(), "baskets") {
		t.Errorf("a listing of one filesystem carries a total of several:\n%s", single.String())
	}
}

// TestWriteListAllTablePrintsNothingWhenNoBasketHasObjects is the other half of FR-60's
// rule about a filesystem without a basket: when none of them has one, the run says
// nothing rather than printing a header over a summary that names a basket nobody listed.
func TestWriteListAllTablePrintsNothingWhenNoBasketHasObjects(t *testing.T) {
	var out bytes.Buffer
	writeListAllTable([]fsBasket{
		{mountPoint: "/proc", uidPath: "/proc/x", absent: true, free: 0},
		{mountPoint: "/sys", uidPath: "/sys/x", absent: true, free: 0},
	}, &out)
	if out.Len() != 0 {
		t.Errorf("a listing with no basket printed %q", out.String())
	}
}

// TestWriteListAllJSONKeepsTheStreamsFormat is FR-60's promise that `--json` does not
// change: the same objects, each naming the basket it came from. Checked per line rather
// than as a whole, because the point is that a reader groups by the field and not by the
// order of the baskets.
func TestWriteListAllJSONKeepsTheStreamsFormat(t *testing.T) {
	baskets := []fsBasket{listBasketOf("/srv/data", 1), listBasketOf("/var", 1)}

	var out bytes.Buffer
	var stderr bytes.Buffer
	if code := writeListAllJSON(baskets, &out, &stderr); code != exitOK {
		t.Fatalf("writeListAllJSON exit = %d, stderr %q", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("printed %d lines, want one object per basket:\n%s", len(lines), out.String())
	}
	for i, b := range baskets {
		var rec map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		trash, _ := rec["trash"].(string)
		if trash != b.uidPath {
			t.Errorf("line %d names the basket %q, want %q", i, trash, b.uidPath)
		}
	}
}
