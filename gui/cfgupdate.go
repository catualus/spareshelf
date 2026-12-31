package main

import (
	"errors"

	"github.com/catualus/spareshelf/internal/config"
)

// updateCfg changes the configuration through config.Update, which holds one
// lock from the load to the save, so a change made by a job finishing in the
// background and one made on the screen at the same moment both land. On a
// first run, with no configuration yet, it writes the default one first, as
// a.cfg() does.
//
// fn runs under that lock: it must not call a.cfg(), config.Load or anything
// that does — sched.step and invalidateViews included — and it should only
// apply a result worked out before it.
func (a *App) updateCfg(fn func(*config.Config) error) error {
	err := config.Update(fn)
	if errors.Is(err, config.ErrNoConfig) {
		if _, err := a.cfg(); err != nil {
			return err
		}
		err = config.Update(fn)
	}
	if err == nil {
		// A source removed, paused or archived changes what the tray and the
		// monitor should say. Left to the half-hourly tick, the tray kept
		// "needs attention" up for a source that was gone. Home says it too.
		beat.poke()
		go dashboardCache.renew()
	}
	return err
}
