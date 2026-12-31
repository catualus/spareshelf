package restic

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Which files a piece has is told by the first byte of what they are called. All the pieces of a
// part together are the part, and each of them is the same as two of those that are half as
// large, for a check to go on where it was once they are made smaller.
func TestThePiecesOfAPart(t *testing.T) {
	const parts = 8
	files := func(piece string) (has [256]bool) {
		t.Helper()
		var n, of int
		if _, err := fmt.Sscanf(piece, "%d/%d", &n, &of); err != nil || n < 1 || n > of || of > MostPieces {
			t.Fatalf("restic is asked for %q (%v)", piece, err)
		}
		for b := range has {
			has[b] = b%of == n-1
		}
		return has
	}
	both := func(a, b [256]bool) (sum [256]bool, twice bool) {
		for i := range sum {
			sum[i], twice = a[i] || b[i], twice || a[i] && b[i]
		}
		return sum, twice
	}
	for part := 1; part <= parts; part++ {
		for pieces := 1; pieces <= MostPieces/parts; pieces *= 2 {
			var all [256]bool
			for i := range pieces {
				one, twice := files(Piece(part, parts, i, pieces)), false
				if all, twice = both(all, one); twice {
					t.Errorf("part %d in %d pieces: some of piece %d was in one before it", part, pieces, i)
				}
				if 2*pieces > MostPieces/parts {
					continue
				}
				halves, _ := both(files(Piece(part, parts, 2*i, 2*pieces)), files(Piece(part, parts, 2*i+1, 2*pieces)))
				if halves != one {
					t.Errorf("part %d: piece %d of %d is not pieces %d and %d of %d", part, i, pieces, 2*i, 2*i+1, 2*pieces)
				}
			}
			if all != files(fmt.Sprintf("%d/%d", part, parts)) {
				t.Errorf("part %d in %d pieces is not all of it", part, pieces)
			}
		}
	}
}

// A check says nothing of how far it is, and neither does a cleanup. What passes through restic
// shows that it gets on: from a folder, through a pipe to another program, and over a connection.
func TestWhatPassesThroughRestic(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only known on Windows")
	}
	was := movingEvery
	movingEvery = 20 * time.Millisecond
	t.Cleanup(func() { movingEvery = was })

	repo, tmp := rcloneRepo(t, "")
	type job struct{}
	ctx := context.WithValue(t.Context(), job{}, "this one") // which is how whoever is told goes by it
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	const size = 24 << 20
	src := filepath.Join(tmp, "src.bin")
	data := make([]byte, size)
	_, _ = rand.Read(data)
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {}); err != nil {
		t.Fatal(err)
	}

	folder := *repo
	folder.URL, folder.Backend, folder.Options = filepath.Join(tmp, "repo"), "local", nil
	several := *repo
	several.Streams = 2
	over, stop := several.withStreams(ctx)
	defer stop()
	for name, r := range map[string]*Repo{"a folder": &folder, "a pipe": repo, "a connection": over} {
		moved, told := int64(0), 0
		r.Moving = func(got context.Context, n int64) {
			if got.Value(job{}) != "this one" {
				t.Errorf("%s: told of another job", name)
			}
			moved += n
			told++
		}
		if err := r.Check(ctx, "1/1", func(Event) {}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// How much it was is only known where it came from a file or through a pipe.
		if told < 3 || name != "a connection" && (moved < size || moved > size*11/10) || moved < size/100 {
			t.Errorf("%s: a check of %d bytes moved %d, in %d goes", name, size, moved, told)
		}

		moved = 0
		if err := r.Prune(ctx, "5G"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if moved == 0 {
			t.Errorf("%s: nothing is told of a cleanup", name)
		}
	}
}
