package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAC21PurgeRejectsOutOfRangeAges(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "fresh"))
	moveTo(t, s.x, "fresh")
	object := filepath.Join(s.uidDir, listIDFor(t, s.x, "fresh"))
	index := filepath.Join(s.uidDir, indexName)
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		unit  byte
		scale time.Duration
	}{
		{'d', 24 * time.Hour},
		{'h', time.Hour},
		{'m', time.Minute},
	} {
		t.Run(string(tc.unit), func(t *testing.T) {
			limit := math.MaxInt64 / int64(tc.scale)
			valid := fmt.Sprintf("%d%c", limit, tc.unit)
			if got, ok := parseOlderThan(valid); !ok || got != time.Duration(limit)*tc.scale {
				t.Errorf("parseOlderThan(%q) = %v, %v; want the last representable age", valid, got, ok)
			}

			invalid := fmt.Sprintf("%d%c", limit+1, tc.unit)
			// Even with -f, rejection must precede selection and any journal write.
			code, out, diag := purgeFrom(t, s.x, "", "--purge", "--older-than="+invalid, "-f")
			if code != exitFailure || out != "" ||
				!strings.Contains(diag, "invalid argument '"+invalid+"' for '--older-than'") {
				t.Errorf("exit=%d, stdout=%q, stderr=%q; want invalid age %q", code, out, diag, invalid)
			}
			if _, err := os.Stat(object); err != nil {
				t.Errorf("fresh object was not retained: %v", err)
			}
			if after, err := os.ReadFile(index); err != nil || !bytes.Equal(after, before) {
				t.Errorf("journal changed after invalid age %q: %v", invalid, err)
			}
		})
	}
}
