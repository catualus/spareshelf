// Package power keeps the machine awake while work is in hand.
//
// A backup cut off by idle sleep is not lost — the next run picks it up — but
// a large upload that keeps being interrupted never finishes, and every
// interruption used to surface as a failure. Holding a power request for as
// long as any job runs stops Windows sleeping from idle, the way a media
// player or a download manager does. It does not stop a sleep the user asks
// for: closing the lid or choosing Sleep still works, and the scheduler copes
// with that separately.
package power

import "sync"

var (
	mu      sync.Mutex
	holders int
	release func()
)

// Hold keeps the system from idle sleep until the returned function is
// called. Holds nest: the machine may sleep again once every one is released.
// A failure to take the request is logged by the caller's platform code and
// otherwise ignored — staying awake is a courtesy, never a reason to refuse
// work.
func Hold(reason string) func() {
	mu.Lock()
	defer mu.Unlock()
	holders++
	if holders == 1 {
		release = acquire(reason)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			defer mu.Unlock()
			holders--
			if holders == 0 && release != nil {
				release()
				release = nil
			}
		})
	}
}

// Held reports whether a hold is in place, for tests and the interface.
func Held() bool {
	mu.Lock()
	defer mu.Unlock()
	return holders > 0
}
