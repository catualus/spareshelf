// Package schedule decides when a source is due to run.
//
// The whole package is stateless: nothing here remembers that a timer was armed
// or that a run was skipped. Every question is answered from the wall clock and
// the last recorded run, which is what makes the awkward cases fall out for
// free.
//
// A desktop machine sleeps, hibernates, gets shut down for a week, and has its
// clock moved by an hour twice a year. A scheduler built on timers has to
// handle each of those explicitly, and misses runs wherever it gets one wrong —
// the classic failure being a backup that silently stops because the machine
// was asleep at 04:00 every night. Recomputing "is this due?" from scratch on a
// cheap poll means a laptop that wakes at 09:00 notices instantly that the
// interval has elapsed, and fires once.
//
// Two kinds of schedule, because backup products converged on both:
//
//	every 1h        keep up with changes as they happen
//	daily at 04:00  one run at a quiet hour
//
// Interval is the default and the one to reach for. Scanning is cheap — some ten
// thousand files take well under a minute, and nothing is uploaded when nothing
// changed — so an hourly scan costs almost nothing and means an hour of work is
// the most you can lose. Daily exists for sources where the run itself
// is expensive, such as a large game archive.
package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RetryAfter is how long to wait before trying a source again after a failure.
//
// Without it a run that failed because the link was down would not be retried
// until its next scheduled time, leaving data unprotected for hours over
// something that usually clears in minutes.
const RetryAfter = 30 * time.Minute

// MinInterval floors how often a source can run.
//
// A scan is cheap but not free, and below this the machine spends more time
// walking the tree than doing anything else — with no benefit, because the
// upload that follows is bounded by the link, not by how often you looked.
const MinInterval = 5 * time.Minute

// Kind is how a schedule expresses itself.
type Kind int

const (
	// Manual never fires on its own.
	Manual Kind = iota
	// Every fires when Interval has elapsed since the last run.
	Every
	// Daily fires once a day at a wall-clock time.
	Daily
)

// Spec is a parsed schedule.
type Spec struct {
	Kind     Kind
	Interval time.Duration // Every
	Hour     int           // Daily
	Minute   int           // Daily
}

// State is what the history knows about a source's last run.
type State struct {
	LastRun time.Time
	LastOK  bool
}

// NeverRun reports whether the source has no recorded run at all.
func (s State) NeverRun() bool { return s.LastRun.IsZero() }

// ClockSlack is how far a recorded run may lie ahead of the clock before that
// is taken to mean the clock moved, rather than ordinary drift between the run
// being recorded and the question being asked.
const ClockSlack = 10 * time.Minute

// Ahead reports whether the last run is dated later than now: recorded while
// the clock was wrong — a flat CMOS battery, a bad time sync — and corrected
// since. Every rule below measures from the last run, and measured from a time
// still to come none of them ever fired: the source said "up to date" and ran
// again only once the clock caught up with its last run, days or years on.
// Such a run says nothing reliable about when the source was last protected,
// so it is treated as due.
func (s State) Ahead(now time.Time) bool {
	return !s.NeverRun() && s.LastRun.After(now.Add(ClockSlack))
}

// Parse reads a schedule string.
//
//	""        manual
//	"manual"  manual
//	"1h"      every hour — any Go duration, floored at MinInterval
//	"04:00"   daily at that local time
//
// The two forms are told apart by the colon, so "90m" and "01:30" cannot be
// confused for one another.
func Parse(s string) (Spec, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "manual" {
		return Spec{Kind: Manual}, nil
	}

	if strings.Contains(s, ":") {
		h, m, _ := strings.Cut(s, ":")
		hour, err := strconv.Atoi(strings.TrimSpace(h))
		if err != nil || hour < 0 || hour > 23 {
			return Spec{}, fmt.Errorf("schedule %q has an invalid hour", s)
		}
		minute, err := strconv.Atoi(strings.TrimSpace(m))
		if err != nil || minute < 0 || minute > 59 {
			return Spec{}, fmt.Errorf("schedule %q has an invalid minute", s)
		}
		return Spec{Kind: Daily, Hour: hour, Minute: minute}, nil
	}

	d, err := time.ParseDuration(s)
	if err != nil {
		return Spec{}, fmt.Errorf("schedule %q is neither a time of day (HH:MM) nor an interval (30m, 1h)", s)
	}
	if d < MinInterval {
		return Spec{}, fmt.Errorf("an interval of %s is below the %s minimum", d, MinInterval)
	}
	return Spec{Kind: Every, Interval: d}, nil
}

// Valid reports whether s is a schedule this package understands.
func Valid(s string) bool {
	_, err := Parse(s)
	return err == nil
}

// Describe renders a schedule for the interface, in words rather than syntax.
func Describe(s string) string {
	spec, err := Parse(s)
	if err != nil {
		return s // show what they typed; the error is reported elsewhere
	}
	switch spec.Kind {
	case Every:
		switch {
		case spec.Interval == time.Hour:
			return "hourly"
		case spec.Interval%time.Hour == 0:
			return fmt.Sprintf("every %d hours", int(spec.Interval/time.Hour))
		default:
			return fmt.Sprintf("every %d min", int(spec.Interval/time.Minute))
		}
	case Daily:
		return fmt.Sprintf("daily at %02d:%02d", spec.Hour, spec.Minute)
	default:
		return "manual"
	}
}

// lastOccurrence is the most recent time a daily schedule came round, at or
// before now. It is the pivot the daily case turns on: a source is behind
// exactly when its last run predates this.
//
// Times are built in now's own location, so a schedule follows local time
// across a DST change rather than drifting by an hour. On the spring-forward
// day a time inside the skipped hour does not exist; time.Date normalises it
// forward, so that one run happens an hour late. That beats skipping the day.
func (s Spec) lastOccurrence(now time.Time) time.Time {
	today := time.Date(now.Year(), now.Month(), now.Day(), s.Hour, s.Minute, 0, 0, now.Location())
	if today.After(now) {
		return today.AddDate(0, 0, -1)
	}
	return today
}

// Next is when this schedule next comes round, ignoring any pending retry.
func Next(sched string, st State, now time.Time) (time.Time, error) {
	spec, err := Parse(sched)
	if err != nil {
		return time.Time{}, err
	}
	switch spec.Kind {
	case Every:
		if st.NeverRun() || st.Ahead(now) {
			return now, nil
		}
		next := st.LastRun.Add(spec.Interval)
		if next.Before(now) {
			return now, nil
		}
		return next, nil
	case Daily:
		next := spec.lastOccurrence(now).AddDate(0, 0, 1)
		// AddDate can land on or before now across a DST fold; step until it does not.
		for !next.After(now) {
			next = next.AddDate(0, 0, 1)
		}
		return next, nil
	default:
		return time.Time{}, fmt.Errorf("manual schedules have no next run")
	}
}

// NextAttempt is when the scheduler will next consider this source — which is
// not the same as its next scheduled time.
//
// A source whose last run failed is retried after RetryAfter, so telling the
// user "tomorrow 04:00" when it will in fact try again in nine minutes is a
// wrong answer, not merely an imprecise one.
func NextAttempt(sched string, st State, now time.Time) (time.Time, error) {
	next, err := Next(sched, st, now)
	if err != nil {
		return time.Time{}, err
	}
	if st.Ahead(now) {
		return now, nil
	}
	if !st.NeverRun() && !st.LastOK {
		if retry := st.LastRun.Add(RetryAfter); retry.After(now) && retry.Before(next) {
			return retry, nil
		}
	}
	return next, nil
}

// Quiet is a span of local time, every day, in which nothing should start —
// "01:00-02:00". A span whose end is before its start runs past midnight.
type Quiet struct {
	from, to int // minutes after midnight
	set      bool
}

// ParseQuiet reads "HH:MM-HH:MM". Empty means no quiet hours.
func ParseQuiet(s string) (Quiet, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Quiet{}, nil
	}
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return Quiet{}, fmt.Errorf("quiet hours %q are not HH:MM-HH:MM", s)
	}
	from, err := Parse(a)
	if err != nil || from.Kind != Daily {
		return Quiet{}, fmt.Errorf("quiet hours %q have an invalid start", s)
	}
	to, err := Parse(b)
	if err != nil || to.Kind != Daily {
		return Quiet{}, fmt.Errorf("quiet hours %q have an invalid end", s)
	}
	q := Quiet{from: from.Hour*60 + from.Minute, to: to.Hour*60 + to.Minute, set: true}
	if q.from == q.to {
		return Quiet{}, fmt.Errorf("quiet hours %q are empty", s)
	}
	return q, nil
}

// Contains reports whether t falls inside the span, in t's own location.
func (q Quiet) Contains(t time.Time) bool {
	if !q.set {
		return false
	}
	m := t.Hour()*60 + t.Minute()
	if q.from < q.to {
		return m >= q.from && m < q.to
	}
	return m >= q.from || m < q.to
}

// Decision is why a source is or is not due, in words fit to show the user.
type Decision struct {
	Due    bool
	Reason string
}

// Due reports whether a source should run now.
//
// A source that has never run is due immediately rather than waiting for its
// first scheduled time. Unprotected data is the thing this application exists
// to fix, and waiting until 04:00 tomorrow to start protecting a folder added
// at lunchtime is the wrong default.
func Due(sched string, st State, now time.Time) Decision {
	spec, err := Parse(sched)
	if err != nil {
		return Decision{Reason: err.Error()}
	}
	if spec.Kind == Manual {
		return Decision{Reason: "manual"}
	}
	if st.NeverRun() {
		return Decision{Due: true, Reason: "never backed up"}
	}
	if st.Ahead(now) {
		return Decision{Due: true, Reason: "the clock has moved back since the last run"}
	}
	if !st.LastOK {
		if now.Sub(st.LastRun) >= RetryAfter {
			return Decision{Due: true, Reason: "retrying after a failed run"}
		}
		return Decision{Reason: "waiting to retry a failed run"}
	}

	switch spec.Kind {
	case Every:
		if now.Sub(st.LastRun) >= spec.Interval {
			return Decision{Due: true, Reason: "due — " + Describe(sched)}
		}
	case Daily:
		if st.LastRun.Before(spec.lastOccurrence(now)) {
			return Decision{Due: true, Reason: "due — " + Describe(sched)}
		}
	}
	return Decision{Reason: "up to date"}
}

// OverdueGrace is the slack added on top of two periods before a source is
// overdue: time for the catch-up run after the PC wakes, or for a large
// upload, to finish before anything is called late.
const OverdueGrace = 2 * time.Hour

// OverdueAfter is how long after its last good run a source on this schedule
// is overdue. Zero for a manual or unreadable schedule: nothing runs it, so it
// cannot be late.
//
// Two periods, not one, so a run that starts late or takes a while does not
// flag the source every time; then OverdueGrace. A daily schedule's period is
// a day. One fixed 48 hours used to serve every schedule, so a source backed
// up every 15 minutes showed green 40 hours after it last worked, and the
// dashboard, the Sources screen and the monitor all agreed it was fine.
func OverdueAfter(sched string) time.Duration {
	spec, err := Parse(sched)
	if err != nil {
		return 0
	}
	var period time.Duration
	switch spec.Kind {
	case Every:
		period = spec.Interval
	case Daily:
		period = 24 * time.Hour
	default:
		return 0
	}
	return 2*period + OverdueGrace
}

// Overdue reports whether a source on this schedule whose last good run was
// at lastGood is overdue at now. A zero lastGood is a source that has never
// run successfully, which is overdue from the start.
func Overdue(sched string, lastGood, now time.Time) bool {
	after := OverdueAfter(sched)
	if after == 0 {
		return false
	}
	return lastGood.IsZero() || now.Sub(lastGood) > after
}
