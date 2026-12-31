package coverage

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// link makes a directory symlink, skipping the test where the OS will not allow
// one. On Windows that needs Developer Mode or elevation, so this is not a
// failure worth failing the suite over.
func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create a symlink here (needs Developer Mode or elevation): %v", err)
		}
		t.Fatal(err)
	}
}

// expand is Expand of folders that skip nothing, looked at afresh. had is what their
// backups have so far.
func expand(t *testing.T, paths []string, had ...string) ([]string, []Link) {
	t.Helper()
	scanned.Lock()
	clear(scanned.m)
	scanned.Unlock()
	expanded, followed, err := Expand(context.Background(), paths, nil, had)
	if err != nil {
		t.Fatal(err)
	}
	return expanded, followed
}

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExpandFollowsALinkOutOfTheTree(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "source")
	out := filepath.Join(base, "elsewhere")
	write(t, filepath.Join(src, "a.txt"))
	write(t, filepath.Join(out, "b.txt"))
	link(t, out, filepath.Join(src, "linked"))

	paths, followed := expand(t, []string{src})
	if len(followed) != 1 {
		t.Fatalf("want one followed link, got %d", len(followed))
	}
	if len(paths) != 2 || paths[1] != filepath.Clean(out) {
		t.Errorf("want the target added as a path, got %v", paths)
	}
}

// A link pointing at its own ancestor would otherwise make restic walk the tree
// inside itself, forever.
func TestExpandRefusesALinkToItsOwnAncestor(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "source")
	write(t, filepath.Join(src, "a.txt"))
	link(t, base, filepath.Join(src, "up"))

	paths, followed := expand(t, []string{src})
	if len(followed) != 0 {
		t.Errorf("a link to an ancestor must not be followed, got %v", followed)
	}
	if len(paths) != 1 {
		t.Errorf("want only the original path, got %v", paths)
	}
}

// Following a link whose target another path already covers adds nothing but
// work, and would put the same files in the snapshot twice over.
func TestExpandSkipsAlreadyCoveredTargets(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b")
	write(t, filepath.Join(a, "one.txt"))
	write(t, filepath.Join(b, "two.txt"))
	link(t, b, filepath.Join(a, "to-b"))

	// b is already a path in its own right.
	paths, followed := expand(t, []string{a, b})
	if len(followed) != 0 {
		t.Errorf("target already covered, should not be followed again: %v", followed)
	}
	if len(paths) != 2 {
		t.Errorf("want the two original paths, got %v", paths)
	}
}

// An empty target is not worth a path of its own.
func TestExpandIgnoresLinksToNothing(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "source")
	empty := filepath.Join(base, "empty")
	write(t, filepath.Join(src, "a.txt"))
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	link(t, empty, filepath.Join(src, "nothing"))

	_, followed := expand(t, []string{src})
	if len(followed) != 0 {
		t.Errorf("an empty target should not be followed: %v", followed)
	}
}

// One level of indirection is a junction someone made on purpose. Two is a
// chain nobody is tracking, and is how a link to a drive root gets pulled in.
func TestExpandDoesNotFollowLinksInsideFollowedTargets(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "source")
	mid := filepath.Join(base, "mid")
	far := filepath.Join(base, "far")
	write(t, filepath.Join(src, "a.txt"))
	write(t, filepath.Join(mid, "b.txt"))
	write(t, filepath.Join(far, "c.txt"))
	link(t, mid, filepath.Join(src, "to-mid"))
	link(t, far, filepath.Join(mid, "to-far"))

	paths, followed := expand(t, []string{src})
	if len(followed) != 1 || followed[0].Target != filepath.Clean(mid) {
		t.Fatalf("want only the first hop followed, got %v", followed)
	}
	for _, p := range paths {
		if p == filepath.Clean(far) {
			t.Error("second hop was followed; chains must stop at one level")
		}
	}
}

func TestWithin(t *testing.T) {
	if !within(filepath.Join("a", "b", "c"), "a") {
		t.Error("a/b/c should be within a")
	}
	if within("a", filepath.Join("a", "b")) {
		t.Error("a is not within a/b")
	}
	// A sibling whose name merely starts with the root's name is not inside it.
	if within("abc", "ab") {
		t.Error("abc is not within ab")
	}
}

// A real Windows junction, which Go reports as neither a symlink nor a
// regular file. Skipping regular files in the scan must not skip these.
func TestScanFindsARealJunction(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "kept.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("cannot make a junction here: %v %s", err, out)
	}
	links, err := scanRoot(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || !links[0].Holds {
		t.Fatalf("junction not found: %+v", links)
	}
	expanded, followed := expand(t, []string{root})
	if len(followed) != 1 || len(expanded) != 2 {
		t.Errorf("junction not followed: %v %+v", expanded, followed)
	}
}

// A folder the source excludes is not entered: restic never backs it up, so a
// link inside it would not be followed by anything. A link elsewhere still is.
func TestScanSkipsExcludedFolders(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "kept.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(root, "ThirdParty", "deep"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "node_modules"), 0o755)
	for _, l := range []string{filepath.Join(root, "ThirdParty", "deep", "link"), filepath.Join(root, "node_modules", "link"), filepath.Join(root, "own")} {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", l, target).CombinedOutput(); err != nil {
			t.Skipf("cannot make a junction here: %v %s", err, out)
		}
	}
	links, err := scanRoot(context.Background(), root, skipper([]string{filepath.Join(root, "ThirdParty"), "**/node_modules/**"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || filepath.Base(links[0].Path) != "own" {
		t.Errorf("found %+v, want only the link outside excluded folders", links)
	}
	if s := skipper([]string{"**/Build/**"}); s(filepath.Join(root, "build")) {
		t.Error("a folder name matched in the wrong case; restic would not exclude it")
	}
}

// A cancelled expand stops, says so, and leaves nothing in the cache: the next
// backup must walk again rather than trust half a walk.
func TestExpandStopsWhenCancelled(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	exp, followed, err := Expand(ctx, []string{root}, nil, nil)
	if err == nil {
		t.Fatal("a cancelled expand returned no error")
	}
	if len(exp) != 1 || len(followed) != 0 {
		t.Fatalf("cancelled expand gave %v, %v; want just the source", exp, followed)
	}
	scanned.Lock()
	_, cached := scanned.m[cacheKey(filepath.Clean(root), nil)]
	scanned.Unlock()
	if cached {
		t.Fatal("a cancelled walk was cached")
	}
}
