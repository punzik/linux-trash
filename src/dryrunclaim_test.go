package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Two operands of one invocation that carry the same base name (FR-38, FR-31). The plan
// has to be the name the real run would claim; the real run puts the first operand into
// the basket before it looks at the second, so the second plan is the suffixed name. A
// plan that probed only the disk would print the same path twice - and the first operand's
// name is what the second would then report.

func TestDryRunGivesTwoSameNamedOperandsTwoNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		// basket makes the basket exist before the run. Without it a real run would create
		// it for the first operand and collide on the second all the same, which is the
		// half FR-38 used to get wrong on purpose ("no basket, so nothing to collide with").
		basket bool
	}{
		{name: "no basket yet"},
		{name: "a basket already there", basket: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixedMoveClock(t)
			scratch := t.TempDir()
			_, basketPath := dryRunScratch(t, scratch)
			uidPath := filepath.Join(basketPath, strconv.Itoa(os.Getuid()))
			if tc.basket {
				uidPath = dryRunBasket(t, basketPath)
			}

			var srcs []string
			for _, dir := range []string{"a", "b"} {
				sub := filepath.Join(scratch, dir)
				if err := os.Mkdir(sub, 0o700); err != nil {
					t.Fatal(err)
				}
				src := filepath.Join(sub, "note")
				if err := os.WriteFile(src, []byte("x"), 0o640); err != nil {
					t.Fatal(err)
				}
				srcs = append(srcs, src)
			}

			o := newOptions()
			o.dryRun = true
			out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
			s := newRunState(o, nil, out, errOut)
			t.Cleanup(func() { s.close() })

			var plans []string
			for _, src := range srcs {
				dst, err := s.moveOperand(src)
				if err != nil {
					t.Fatalf("moveOperand(%s): %v (stderr %q)", src, err, errOut.String())
				}
				plans = append(plans, dst)
			}

			// The base name is the one the stamp of fixedMoveClock produces, and the
			// suffix is the one AC-13 observes from a real run of operands that share a
			// base name (there with three, the third keeping the second's place).
			base := filepath.Join(uidPath, "261128112233-note")
			if want := []string{base, base + "-1"}; strings.Join(plans, " ") != strings.Join(want, " ") {
				t.Errorf("plans = %q, want %q", plans, want)
			}
			for i, src := range srcs {
				want := "trash: (dry-run) " + quoteName(src) + " -> " + quoteName(plans[i]) + "\n"
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", errOut.String(), want)
				}
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty: nothing moved, so there is nothing for stdout to say", out.String())
			}

			// The plan is still only a plan, in both basket states.
			for _, src := range srcs {
				if _, err := lstatPath(src); err != nil {
					t.Errorf("%s: the operand tree changed: %v", src, err)
				}
			}
			if _, err := lstatPath(uidPath); tc.basket && err != nil {
				t.Errorf("%s: the basket went away: %v", uidPath, err)
			} else if !tc.basket && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: err = %v, want it absent: reporting a plan must not create the basket (AC-25)",
					uidPath, err)
			} else if !tc.basket {
				if _, err := lstatPath(basketPath); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s: err = %v, want the trash root absent too: a plan creates nothing (AC-25)",
						basketPath, err)
				}
			}
			if entries, err := os.ReadDir(uidPath); tc.basket && err == nil {
				if len(entries) != 0 {
					t.Errorf("%s holds %d entries, want none: a plan writes nothing", uidPath, len(entries))
				}
			}
		})
	}
}
