package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const purgeMountParentNS = "TRASH_TEST_PURGE_MOUNT_PARENT_NS"

func TestAC21aPurgeRefusesMountBoundaries(t *testing.T) {
	if os.Getenv("TMPDIR") != "/scratch" {
		t.Skip("requires Docker-gate scratch")
	}
	ns, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		t.Fatal(err)
	}
	if parent := os.Getenv(purgeMountParentNS); parent != "" {
		if parent == ns || os.Getuid() != 0 {
			t.Fatal("mount fixture requires a separate root-mapped mount namespace")
		}
		t.Run("nested tmpfs", func(t *testing.T) { purgeMountCase(t, "tmpfs") })
		t.Run("nested directory bind", func(t *testing.T) { purgeMountCase(t, "dir") })
		t.Run("nested file bind", func(t *testing.T) { purgeMountCase(t, "file") })
		t.Run("bind on object root", func(t *testing.T) { purgeMountCase(t, "root") })
		return
	}
	unshare := requireMountNamespace(t)
	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^TestAC21aPurgeRefusesMountBoundaries$", "-test.v")
	cmd.Env = append(os.Environ(), purgeMountParentNS+"="+ns)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("namespace child: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP:") {
		t.Skipf("no live mount coverage:\n%s", out)
	}
	t.Logf("namespace child:\n%s", out)
}

func purgeMountCase(t *testing.T, kind string) {
	s := newListScratch(t)
	root, err := filepath.EvalSymlinks(s.root)
	if err != nil || !strings.HasPrefix(root, "/scratch/") {
		t.Fatalf("fixture is not under gate scratch: %q, %v", root, err)
	}
	operand := filepath.Join(s.x, "a-tree")
	if err := os.Mkdir(operand, 0o700); err != nil {
		t.Fatal(err)
	}
	if kind == "root" {
		writeFile(t, filepath.Join(operand, "plain"))
	} else {
		for _, name := range []string{"first", "second"} {
			path := filepath.Join(operand, name)
			if kind == "file" {
				writeFile(t, path)
			} else {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(path, "plain"))
			}
		}
	}
	writeFile(t, filepath.Join(s.x, "z-other"))
	moveTo(t, s.x, "a-tree", "z-other")
	id := listIDFor(t, s.x, "a-tree")
	other := listIDFor(t, s.x, "z-other")
	if id >= other {
		t.Fatalf("test requires refused ID %q to sort before %q", id, other)
	}
	tree := filepath.Join(s.uidDir, id)
	target, plain, wantPath := tree, filepath.Join(tree, "plain"), id
	parentFD := openPathForIndex(t, s.uidDir)
	if kind != "root" {
		parentFD = openPathForIndex(t, tree)
		entries, err := readBasketEntries(parentFD)
		if err != nil || len(entries) != 2 {
			t.Fatalf("fixture entries: %q, %v", entries, err)
		}
		// Mount on the later entry in traversal order. Without a preflight,
		// the walker would delete the first one before finding the mount.
		plain = filepath.Join(tree, entries[0])
		if kind != "file" {
			plain = filepath.Join(plain, "plain")
		}
		target = filepath.Join(tree, entries[1])
		wantPath += "/" + entries[1]
	}
	source := filepath.Join(s.y, "outside")
	marker := filepath.Join(source, "marker")
	args := []string{"--bind", source}
	switch kind {
	case "tmpfs":
		args = []string{"-t", "tmpfs", "tmpfs"}
	case "file":
		writeFile(t, source)
		marker = source
	default:
		if err := os.Mkdir(source, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, marker)
	}
	out, err := exec.Command("mount", append(args, target)...).CombinedOutput()
	if err != nil {
		t.Skipf("private mount unavailable: %v\n%s", err, out)
	}
	unmount := func() {
		t.Helper()
		if n := countMountEntriesUnder(t, "/proc/self/mountinfo", target); n != 0 {
			if out, err := exec.Command("umount", target).CombinedOutput(); err != nil {
				t.Fatalf("unmount test fixture: %v\n%s", err, out)
			}
		}
	}
	t.Cleanup(unmount)
	if countMountEntriesUnder(t, "/proc/self/mountinfo", target) == 0 {
		t.Fatal("fixture did not create a mount")
	}
	if kind == "tmpfs" {
		marker = filepath.Join(target, "marker")
		writeFile(t, marker)
	} else {
		// Prove the bind case won't pass with a device-only check.
		basketStat, err := lstatPath(s.uidDir)
		if err != nil {
			t.Fatal(err)
		}
		mountStat, err := lstatPath(target)
		if err != nil || mountStat.Dev != basketStat.Dev {
			t.Fatalf("bind must share the basket device: dev=%d err=%v", mountStat.Dev, err)
		}
	}

	code, _, diag := purgeFrom(t, s.x, "", "--purge", id, other, "-f")
	if code != exitFailure || !strings.Contains(diag, quoteName(wantPath)+": refusing to cross a mount boundary") {
		t.Errorf("purge exit=%d, stderr=%q; want refusal naming %q", code, diag, wantPath)
	}
	// Also enter the deletion pass directly, as if the mount had appeared
	// after a successful preflight. All paths here are private fixtures.
	mount, err := purgeMountID(parentFD)
	if err != nil {
		t.Fatal(err)
	}
	if err := walkPurgeObject(parentFD, filepath.Base(target), wantPath, mount, true); err == nil ||
		!strings.Contains(err.Error(), "refusing to cross a mount boundary") {
		t.Errorf("deletion pass did not refuse the mount: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("mounted data changed: %v", err)
	}
	unmount()
	if _, err := os.Stat(plain); err != nil {
		t.Errorf("preflight removed data from the refused object: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.uidDir, other)); !os.IsNotExist(err) {
		t.Errorf("the independent object was not removed: %v", err)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != stateTrashed {
		t.Errorf("refused record state=%q, want %q", rec.State, stateTrashed)
	}
	if rec := lastRecord(t, s.uidDir, other); rec.State != statePurged {
		t.Errorf("independent record state=%q, want %q", rec.State, statePurged)
	}
}
