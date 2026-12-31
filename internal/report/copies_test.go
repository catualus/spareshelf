package report

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
)

// How a folder stands that goes to a server and to a drive. It is as well off as the best
// of the two says, and each is still told about by itself.
func TestAFolderStandsAsWellAsItsBestBackup(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	const h, day = time.Hour, 24 * time.Hour
	at := func(ago time.Duration, how history.Outcome, says string) history.Run {
		return history.Run{Started: now.Add(-ago), Action: history.ActionBackup, Outcome: how, ErrorMessage: says}
	}
	good := func(ago time.Duration) history.Standing {
		r := at(ago, history.OutcomeSuccess, "")
		return history.Standing{Last: r, Good: r}
	}
	partly := func(ago time.Duration) history.Standing {
		r := at(ago, history.OutcomePartial, "one was open")
		return history.Standing{Last: r, Good: r}
	}
	fails := func(ago, since time.Duration) history.Standing {
		st := history.Standing{Last: at(ago, history.OutcomeFailed, "no luck")}
		if since > 0 {
			st.Good = at(since, history.OutcomeSuccess, "")
		}
		return st
	}
	never, deleted := history.Standing{}, history.Standing{Deleted: true}

	// says is a state in a few words: where, how, and how long ago the last good one was.
	says := func(c Copy) string {
		how := "good"
		switch {
		case c.Deleted:
			how = "deleted"
		case c.NeverRun:
			how = "never"
		case !c.LastOK:
			how = "failed"
		case c.Partial:
			how = "partial"
		}
		if c.Overdue {
			how += " late"
		}
		if !c.LastGood.IsZero() {
			how += fmt.Sprintf(" %v", now.Sub(c.LastGood))
		}
		return c.Repo + " " + how
	}

	for _, x := range []struct {
		name          string
		server, drive history.Standing
		out           string // which of the two is out of reach
		whole, each   string
	}{
		{"both are fine", good(3 * h), good(2 * h), "",
			"drive good 2h0m0s", "server good 3h0m0s, drive good 2h0m0s"},
		{"one of them has everything", partly(h), good(5 * h), "",
			"drive good 5h0m0s", "server partial 1h0m0s, drive good 5h0m0s"},
		{"neither has", partly(h), partly(5 * h), "",
			"server partial 1h0m0s", "server partial 1h0m0s, drive partial 5h0m0s"},
		{"one fails", fails(h, 25*h), good(26 * h), "",
			"drive good 26h0m0s", "server failed 25h0m0s, drive good 26h0m0s"},
		{"one is late", good(4 * day), good(h), "",
			"drive good 1h0m0s", "server good late 96h0m0s, drive good 1h0m0s"},
		{"one was only just added", good(h), never, "",
			"server good 1h0m0s", "server good 1h0m0s, drive never late"},
		{"what was in one is deleted", deleted, good(h), "",
			"drive good 1h0m0s", "server deleted late, drive good 1h0m0s"},
		{"neither is fine", fails(h, 4*day), good(3 * day), "",
			"drive good late 72h0m0s", "server failed late 96h0m0s, drive good late 72h0m0s"},
		{"the newer one fails", fails(h, 3*day), good(4 * day), "",
			"server failed late 72h0m0s", "server failed late 72h0m0s, drive good late 96h0m0s"},
		{"one fails, and the other was never tried", fails(h, 0), never, "",
			"server failed late", "server failed late, drive never late"},
		{"both are deleted", deleted, deleted, "",
			"server deleted late", "server deleted late, drive deleted late"},

		// A drive in a drawer is as it should be, as long as the server has everything.
		{"the drive is in a drawer", good(h), good(20 * day), "drive",
			"server good 1h0m0s", "server good 1h0m0s, drive good 480h0m0s"},
		{"for too long", good(h), good(31 * day), "drive",
			"server good 1h0m0s", "server good 1h0m0s, drive good late 744h0m0s"},
		{"and was never plugged in", good(h), never, "drive",
			"server good 1h0m0s", "server good 1h0m0s, drive never"},
		{"and the server has not", good(4 * day), good(20 * day), "drive",
			"server good late 96h0m0s", "server good late 96h0m0s, drive good late 480h0m0s"},
		// What was backed up there weeks ago is not what the folder is at now.
		{"and the server left something out", partly(h), good(20 * day), "drive",
			"server partial 1h0m0s", "server partial 1h0m0s, drive good 480h0m0s"},

		// So is a NAS that is off, or a server that can't be reached from here, for a while.
		{"the server gives no answer", good(4 * day), good(h), "server",
			"drive good 1h0m0s", "server good 96h0m0s, drive good 1h0m0s"},
		{"it has given none for too long", good(8 * day), good(h), "server",
			"drive good 1h0m0s", "server good late 192h0m0s, drive good 1h0m0s"},
		{"it never got anything", never, good(h), "server",
			"drive good 1h0m0s", "server never late, drive good 1h0m0s"},
		{"nor is there anything newer on the drive", good(4 * day), good(3 * day), "server",
			"drive good late 72h0m0s", "server good late 96h0m0s, drive good late 72h0m0s"},
	} {
		cfg := &config.Config{Repos: []config.Repo{{Name: "server"}, {Name: "drive"}},
			Sources: []config.Source{{ID: "docs", Paths: []string{`D:\Docs`}, Enabled: true, Schedule: "04:00",
				Repo: "server", Also: []string{"drive"}}}}
		l := Look{now: now, absent: map[string]string{}, standings: history.Standings{
			{Source: "docs", Repo: "server"}: x.server, {Source: "docs", Repo: "drive"}: x.drive,
			{Source: "other", Repo: "server"}: good(h),
		}}
		switch x.out {
		case "drive":
			l.absent["drive"] = "the drive BACKUP"
		case "server":
			l.silent = map[string]bool{"server": true}
		}
		whole, each := l.Of(cfg.Resolve(cfg.Sources[0]))
		var all []string
		for _, c := range each {
			all = append(all, says(c))
		}
		if says(whole) != x.whole || strings.Join(all, ", ") != x.each {
			t.Errorf("%s: the folder is %q, and its backups %q; want %q and %q", x.name, says(whole), all, x.whole, x.each)
		}
		if failed := !whole.LastOK && !whole.NeverRun; failed != (whole.LastError == "no luck") || (each[1].Absent != "") != (x.out == "drive") {
			t.Errorf("%s: it says %q, and the drive that is missing is %q", x.name, whole.LastError, each[1].Absent)
		}
	}
}

// A folder that was given other storage goes on by its last backup in the one before, until
// it has one where it goes now. What went wrong there is no more to be said of it.
func TestAFolderThatMovedGoesByWhatItHas(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	run := func(ago time.Duration, how history.Outcome) history.Run {
		return history.Run{Started: now.Add(-ago), Action: history.ActionBackup, Outcome: how, ErrorMessage: string(how)}
	}
	worked, failed := run(3*time.Hour, history.OutcomeSuccess), run(time.Hour, history.OutcomeFailed)
	for name, x := range map[string]struct {
		before, now history.Standing
		ok, never   bool
		good        time.Time
		deleted     bool
	}{
		"nothing is there yet":        {history.Standing{Last: worked, Good: worked}, history.Standing{}, true, false, worked.Started, false},
		"it failed before it moved":   {history.Standing{Last: failed, Good: worked}, history.Standing{}, true, false, worked.Started, false},
		"it fails there too":          {history.Standing{Last: worked, Good: worked}, history.Standing{Last: failed}, false, false, worked.Started, false},
		"and was never backed up":     {history.Standing{Last: failed}, history.Standing{}, false, true, time.Time{}, false},
		"what it had is deleted":      {history.Standing{Deleted: true}, history.Standing{}, false, true, time.Time{}, true},
		"and there is one there now":  {history.Standing{Deleted: true}, history.Standing{Last: worked, Good: worked}, true, false, worked.Started, false},
		"which is all that there was": {history.Standing{Deleted: true}, history.Standing{Deleted: true}, false, true, time.Time{}, true},
	} {
		cfg := &config.Config{Repos: []config.Repo{{Name: "usb"}, {Name: "nas"}},
			Sources: []config.Source{{ID: "docs", Paths: []string{`D:\Docs`}, Enabled: true, Schedule: "04:00", Repo: "nas"}}}
		l := Look{now: now, standings: history.Standings{{Source: "docs", Repo: "usb"}: x.before, {Source: "docs", Repo: "nas"}: x.now}}
		c, each := l.Of(cfg.Resolve(cfg.Sources[0]))
		if c.Repo != "nas" || c.LastOK != x.ok || c.NeverRun != x.never || !c.LastGood.Equal(x.good) || c.Deleted != x.deleted || len(each) != 1 {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// Storage that was taken back, or that has lost its archive, is not what a folder is told of
// by as long as there is another, though it comes first and nothing was ever backed up to
// either. It is not late there, and with nothing else it is what there is to tell of.
func TestAFolderIsNotToldOfByStorageThatIsGone(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	good := history.Run{Started: now.Add(-time.Hour), Action: history.ActionBackup, Outcome: history.OutcomeSuccess}
	for name, x := range map[string]struct {
		s         config.Source
		standings history.Standings
		repo      string
		gone      bool
		late      []bool
	}{
		"before its first backup in the other": {config.Source{Repo: "theirs", Also: []string{"mine"}},
			nil, "mine", false, []bool{true, true}},
		"with one in the other": {config.Source{Repo: "theirs", Also: []string{"mine"}},
			history.Standings{{Source: "docs", Repo: "mine"}: {Last: good, Good: good}}, "mine", false, []bool{false, false}},
		"archived to both": {config.Source{Repo: "theirs", Also: []string{"mine"}, Archived: true,
			ArchiveSnapshot: "a", ArchivedAlso: map[string]string{"mine": "b"}}, nil, "mine", false, []bool{false, false}},
		"archived, and the first has it no more": {config.Source{Repo: "usb", Also: []string{"mine"}, Archived: true,
			ArchivedAlso: map[string]string{"mine": "b"}}, nil, "mine", false, []bool{false, false}},
		"archived before it was written down where": {config.Source{Repo: "usb", Also: []string{"mine"}, Archived: true},
			nil, "usb", false, []bool{false, false}},
		"with nothing else": {config.Source{Repo: "theirs"}, nil, "theirs", true, []bool{true}},
	} {
		cfg := &config.Config{Repos: []config.Repo{{Name: "theirs", TakenBack: &config.TakenBack{At: now}}, {Name: "mine"}, {Name: "usb"}}}
		x.s.ID, x.s.Paths, x.s.Enabled, x.s.Schedule = "docs", []string{`D:\Docs`}, true, "04:00"
		l := TakeLook(cfg, now, nil)
		l.standings = x.standings
		whole, each := l.Of(cfg.Resolve(x.s))
		var late []bool
		for _, c := range each {
			late = append(late, c.Overdue)
		}
		if whole.Repo != x.repo || whole.Gone != x.gone || !slices.Equal(late, x.late) {
			t.Errorf("%s: it is told of by %s, gone: %v, and is late there: %v", name, whole.Repo, whole.Gone, late)
		}
	}
}

// Without a schedule, or archived, a folder is never late; and with nowhere to go it is.
func TestWhoCanBeLate(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for name, x := range map[string]struct {
		s    config.Source
		late string
	}{
		"daily":      {config.Source{Schedule: "04:00", Enabled: true}, "never run"},
		"by hand":    {config.Source{Schedule: config.ScheduleManual, Enabled: true}, ""},
		"paused":     {config.Source{Schedule: "04:00"}, ""},
		"archived":   {config.Source{Schedule: "04:00", Enabled: true, Archived: true}, ""},
		"no storage": {config.Source{Schedule: "04:00", Enabled: true}, "never run"},
	} {
		cfg := &config.Config{Repos: []config.Repo{{Name: "usb"}},
			Categories: []config.Category{{ID: "documents", Schedule: "04:00"}}}
		if name == "no storage" {
			cfg.Repos = nil
		}
		x.s.ID, x.s.Category, x.s.Paths = "docs", "documents", []string{`D:\Docs`}
		c, _ := (Look{now: now}).Of(cfg.Resolve(x.s))
		if c.OverdueBy != x.late || c.Overdue != (x.late != "") {
			t.Errorf("%s: late %v, %q; want %q", name, c.Overdue, c.OverdueBy, x.late)
		}
	}
}
