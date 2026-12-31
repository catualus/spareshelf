package restic

import (
	"context"
	"os"
	"time"
)

// movingEvery is how often Repo.Moving is told.
var movingEvery = 2 * time.Second

// meter tells r.Moving how much p reads and writes, until stop is called.
//
// A check or a cleanup of restic's says nothing of how far it is, and goes on for hours without
// a word, just as one does that has hung. What passes through the process tells the two apart.
func (r *Repo) meter(ctx context.Context, p *os.Process) (stop func()) {
	if r.Moving == nil {
		return func() {}
	}
	over, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var told int64
		tell := func() {
			if now := passed(p); now > told {
				r.Moving(ctx, now-told)
				told = now
			}
		}
		t := time.NewTicker(movingEvery)
		defer t.Stop()
		for {
			select {
			case <-over:
				tell()
				return
			case <-t.C:
				tell()
			}
		}
	}()
	return func() {
		close(over)
		<-done
	}
}
