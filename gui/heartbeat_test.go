package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
)

func TestAssessHealth(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local)
	a := config.Source{ID: "a", Name: "Alpha", Schedule: "04:00", Paths: []string{`D:\Alpha`}, Repo: "Theirs"}
	b := config.Source{ID: "b", Name: "Beta", Schedule: "6h", Repo: "Theirs"}
	run := func(id string, ago time.Duration, o history.Outcome) history.Run {
		return history.Run{SourceID: id, Started: now.Add(-ago), Action: history.ActionBackup, Outcome: o, ErrorMessage: "boom"}
	}
	failed := func(id, repo string, ago time.Duration) history.Run {
		r := run(id, ago, history.OutcomeFailed)
		r.Repo = repo
		return r
	}
	stopped := func(id, repo string, ago time.Duration) history.Run {
		r := failed(id, repo, ago)
		r.Stopped, r.ErrorMessage = true, "No such host has stopped the space they gave you, so nothing more can be stored in it."
		return r
	}
	partly := func(id string, ago time.Duration) history.Run {
		r := run(id, ago, history.OutcomePartial)
		r.ErrorCount = 2
		return r
	}
	up := 3 * time.Hour
	const day = 24 * time.Hour

	cases := []struct {
		name     string
		runs     []history.Run // newest first
		refused  map[history.Place]refusal
		uptime   time.Duration
		raised   []string
		known    map[string]time.Duration // for how long each problem is
		running  []string
		absent   []string
		unplaced []string
		full     string // what a backup would wait for
		waiting  []string
		damaged  []DamagedStorage
		lost     []LostStorage
		orphaned map[string]string
		shut     StoppedStorage
		idle     []config.Source
		want     health.Result
		mention  string // what the monitor is told
		here     string // and what this PC says, where that is more
	}{
		{
			// Their last backups were fine, and are deleted.
			name:     "storage that its owner took back is one problem, for every source that went there",
			runs:     []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			lost:     []LostStorage{{Name: "Theirs", LentBy: "Cat", Waiting: true, Archived: []string{"Films"}}},
			orphaned: map[string]string{"a": "Theirs", "b": "Theirs"},
			uptime:   10 * time.Minute,
			want:     health.Fail,
			mention: "2 of 2 scheduled folders need attention\n“Theirs” was taken back by its owner, so its folders are no longer backed up. " +
				"What was archived there is lost: Films",
			here: "Cat has taken back “Theirs”, so its folders are no longer backed up. What was archived there is lost: Films",
		},
		{
			name:     "and counts for those alone, beside what is wrong with another",
			runs:     []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", 72*time.Hour, history.OutcomeSuccess)},
			lost:     []LostStorage{{Name: "Theirs", LentBy: "Cat", Waiting: true}},
			orphaned: map[string]string{"a": "Theirs"},
			want:     health.Fail,
			mention: "2 of 2 scheduled folders need attention\nBeta has not been backed up for 3 days\n" +
				"“Theirs” was taken back by its owner, so its folders are no longer backed up",
		},
		{
			name:    "what was archived there stays lost once the sources go somewhere else",
			runs:    []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			lost:    []LostStorage{{Name: "Theirs", LentBy: "Cat", Archived: []string{"Films"}}},
			want:    health.Fail,
			mention: "The storage needs attention\n“Theirs” was taken back by its owner. What was archived there is lost: Films",
			here:    "Cat has taken back “Theirs”. What was archived there is lost: Films",
		},
		{
			name: "with nothing of this PC in it, nothing is wrong",
			runs: []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			lost: []LostStorage{{Name: "Theirs", LentBy: "Cat"}},
			want: health.Success,
		},
		{
			// It is not tried again before its next turn, so a second failure can be a day
			// away. And an owner may be called what restic says of a line that is down.
			name: "storage that its owner stopped is known the first time, and is one problem for all of its sources",
			runs: []history.Run{stopped("a", "Theirs", time.Hour), stopped("b", "Theirs", 2*time.Hour),
				run("a", 30*time.Hour, history.OutcomeSuccess), run("b", 8*time.Hour, history.OutcomeSuccess)},
			shut:    StoppedStorage{Name: "Theirs", LentBy: "No such host"},
			uptime:  10 * time.Minute,
			want:    health.Fail,
			mention: "2 of 2 scheduled folders need attention\n“Theirs” was stopped by its owner, so its folders are no longer backed up",
			here:    "No such host has stopped “Theirs”, so its folders are no longer backed up",
		},
		{
			// Which is no different for one that has not had its turn since.
			name: "whether it has turned them away yet or not, and with what would go with it",
			runs: []history.Run{stopped("b", "Theirs", time.Hour), run("a", 2*time.Hour, history.OutcomeSuccess), run("b", 8*time.Hour, history.OutcomeSuccess)},
			shut: StoppedStorage{Name: "Theirs", LentBy: "Cat", Archived: []OnlyThere{{ID: "films", Name: "Films"}, {Name: "Clips — archived recordings"}}},
			want: health.Fail,
			mention: "2 of 2 scheduled folders need attention\n“Theirs” was stopped by its owner, so its folders are no longer backed up. " +
				"Archived only there: Films and Clips — archived recordings. Bring them back while you can",
			here: "Cat has stopped “Theirs”, so its folders are no longer backed up. " +
				"Archived only there: Films and Clips — archived recordings. Bring them back while you can",
		},
		{
			// Nothing is turned away there, so nobody was told until it was too late.
			name:    "storage with nothing but an archive in it is stopped",
			runs:    []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			shut:    StoppedStorage{Name: "Attic", LentBy: "Cat", Archived: []OnlyThere{{ID: "films", Name: "Films"}}},
			want:    health.Fail,
			mention: "The storage needs attention\n“Attic” was stopped by its owner. Archived only there: Films. Bring it back while you can",
			here:    "Cat has stopped “Attic”. Archived only there: Films. Bring it back while you can",
		},
		{
			name:    "or with folders that are backed up when somebody asks for it, which is worth a word",
			runs:    []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			shut:    StoppedStorage{Name: "Attic", LentBy: "Cat"},
			idle:    []config.Source{{ID: "c", Name: "Gamma", Repo: "Theirs", Also: []string{"Attic"}}},
			want:    health.Success,
			mention: "\n“Attic” was stopped by its owner, so nothing more can be stored there",
			here:    "Cat has stopped “Attic”, so nothing more can be stored there",
		},
		{
			name: "and with nothing of this PC's in it, there is nothing to say",
			runs: []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			shut: StoppedStorage{Name: "Attic", LentBy: "Cat"},
			idle: []config.Source{{ID: "c", Name: "Gamma", Repo: "Theirs"}},
			want: health.Success,
		},
		{
			name: "a folder goes somewhere else since, or was let in again",
			runs: []history.Run{run("a", time.Hour, history.OutcomeSuccess), stopped("b", "Elsewhere", 2*time.Hour),
				stopped("a", "Theirs", 3*time.Hour), run("b", 8*time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			// It is about to be backed up, and what it was turned away for is no failure.
			name: "its owner has just opened it again",
			runs: []history.Run{run("b", time.Hour, history.OutcomeSuccess), stopped("a", "Theirs", 8*time.Hour), stopped("a", "Theirs", 32*time.Hour),
				run("a", 72*time.Hour, history.OutcomeSuccess)},
			want:    health.Success,
			mention: "1 of 2 scheduled folders healthy; newest backup 1 hour ago\nAlpha has not been backed up for 3 days",
			here:    "Alpha has not been backed up for 3 days",
		},
		{
			name: "and the next one there went wrong for another reason",
			runs: []history.Run{run("b", time.Hour, history.OutcomeSuccess), failed("a", "Theirs", 2*time.Hour), stopped("a", "Theirs", 8*time.Hour),
				run("a", 72*time.Hour, history.OutcomeSuccess)},
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 3 days",
		},
		{
			// Somebody had hardly added new storage when Spareshelf warned them of two
			// failures in the one that was taken back.
			name: "nor does what failed in other storage count for one that goes here since",
			runs: []history.Run{run("a", time.Hour, history.OutcomeSuccess), failed("b", "Elsewhere", 2*time.Hour),
				failed("b", "Elsewhere", 3*time.Hour), run("b", 8*time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			// That a check had found damage was reported to nobody: every source
			// had been backed up, so all was healthy.
			name:    "storage that lost something is a problem, however well the backups go",
			runs:    []history.Run{run("a", time.Hour, history.OutcomeSuccess), run("b", time.Hour, history.OutcomeSuccess)},
			damaged: []DamagedStorage{{Name: "Drive", Found: now.Add(-24 * time.Hour)}},
			want:    health.Fail,
			mention: "The storage needs attention\nSome of what is stored in Drive is damaged, which was found on 13 Dec at 12:00",
		},
		{
			name: "and is none of the sources that are counted",
			runs: []history.Run{run("a", time.Hour, history.OutcomeSuccess),
				failed("b", "Theirs", time.Hour), failed("b", "Theirs", 7*time.Hour)},
			damaged: []DamagedStorage{{Name: "Drive", Found: now.Add(-24 * time.Hour)}},
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nBeta failed 2 times in a row",
		},
		{
			// A source that could not run was left out of the verdict, so a PC
			// with nowhere to back anything up to was reported as healthy.
			name:     "a PC with no storage is reported once, for every source that waits for it",
			unplaced: []string{"a", "b"},
			want:     health.Fail,
			mention:  "2 of 2 scheduled folders need attention\nNo storage has been set up yet",
		},
		{
			name:     "though not while it is still being set up",
			unplaced: []string{"a", "b"},
			uptime:   10 * time.Minute,
			want:     health.Wait,
		},
		{
			name:     "unless it had already been reported",
			unplaced: []string{"a", "b"},
			uptime:   10 * time.Minute,
			raised:   []string{noStorageID},
			want:     health.Fail,
			mention:  "No storage has been set up yet",
		},
		{
			name:    "a first backup that is uploading is no alarm, and it is said that there is none yet",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			running: []string{"a"},
			want:    health.Success,
			mention: "Spareshelf is running; 1 of 2 scheduled folders healthy; newest backup 1 hour ago\n" +
				"Alpha is being backed up, and has no complete backup yet",
		},
		{
			// It had been reported as healthy for as long as somebody had their PC on for less
			// than it took, which may be for ever.
			name:    "until it has taken two weeks",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			running: []string{"a"},
			known:   map[string]time.Duration{"a:stale": 14 * day},
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nAlpha is being backed up, and has no complete backup yet",
		},
		{
			name:    "a clock that was wrong when it was first known does not shorten that",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			running: []string{"a"},
			known:   map[string]time.Duration{"a:stale": -400 * day},
			want:    health.Success,
			mention: "\nAlpha is being backed up, and has no complete backup yet",
		},
		{
			name:    "and what there was to say before it began is no alarm any more",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			running: []string{"a"},
			raised:  []string{"a:stale"},
			want:    health.Success,
			mention: "\nAlpha is being backed up, and has no complete backup yet",
		},
		{
			name:    "the same goes for one that is late, and is being caught up",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 30*day, history.OutcomeSuccess)},
			running: []string{"a"},
			want:    health.Success,
			mention: "\nAlpha is being backed up, and its last complete backup is 30 days old",
		},
		{
			// Every try had the monitor say that all was well again, and then that it was not.
			name:    "but once that was reported, only a complete backup puts it right",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 30*day, history.OutcomeSuccess)},
			running: []string{"a"},
			raised:  []string{"a:stale"},
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nAlpha is being backed up, and its last complete backup is 30 days old",
		},
		{
			name:    "a first backup that failed just now is tried again soon",
			runs:    []history.Run{run("a", 20*time.Minute, history.OutcomeFailed), run("b", time.Hour, history.OutcomeSuccess)},
			want:    health.Success,
			mention: "\nAlpha has never been backed up successfully",
		},
		{
			name:    "and if it is not, that is news",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 2*time.Hour, history.OutcomeFailed)},
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nAlpha has never been backed up successfully",
		},
		{
			// On the first day of a new PC two folders can upload for hours, and
			// the third had the monitor send an email about it.
			name:    "nor is a first backup late that waits for others to finish",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			full:    "the backups of Gamma and Delta",
			want:    health.Success,
			mention: "\nAlpha has not been backed up yet, and waits for the backups of Gamma and Delta to finish",
		},
		{
			name:    "for two weeks at the most",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			full:    "the backups of Gamma and Delta",
			known:   map[string]time.Duration{"a:stale": 15 * day},
			want:    health.Fail,
			mention: "Alpha has not been backed up yet, and waits for the backups of Gamma and Delta to finish",
		},
		{
			// A program can have a file open whenever this PC is on. Nobody was ever told that
			// it is in no backup.
			name: "every backup for a week has left something out",
			runs: []history.Run{partly("a", time.Hour), run("b", time.Hour, history.OutcomeSuccess), partly("a", day), run("a", 2*day, history.OutcomeFailed),
				partly("a", 7*day), run("a", 8*day, history.OutcomeSuccess)},
			want: health.Success,
			mention: "Spareshelf is running; 1 of 2 scheduled folders healthy; newest backup 1 hour ago\n" +
				"Some files in Alpha have been left out of every backup since 7 December",
		},
		{
			name:    "which is no alarm either after it was said once",
			runs:    []history.Run{partly("a", time.Hour), run("b", time.Hour, history.OutcomeSuccess), partly("a", 7*day)},
			raised:  []string{"a:left out"},
			known:   map[string]time.Duration{"a:left out": 90 * day},
			want:    health.Success,
			mention: "\nSome files in Alpha have been left out of every backup since 7 December",
		},
		{
			name: "one did not, or it is only since yesterday",
			runs: []history.Run{partly("a", time.Hour), partly("b", time.Hour), partly("a", day), run("a", 2*day, history.OutcomeSuccess),
				partly("b", 2*day), partly("a", 7*day)},
			want:    health.Success,
			mention: "2 scheduled folders healthy; newest backup 1 hour ago",
		},
		{
			name:    "though it is when it could not start then either",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			full:    "a restore",
			absent:  []string{"a"},
			want:    health.Fail,
			mention: "Alpha has never been backed up",
		},
		{
			// It said only for how long, and nothing of the two uploads that it was because of.
			name:    "and a later backup is late by its schedule, whatever else runs",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			full:    "the backups of Gamma and Delta",
			waiting: []string{"a"},
			want:    health.Fail,
			mention: "\nAlpha has not been backed up for 3 days: it waits for the backups of Gamma and Delta to finish",
			here:    "Alpha has not been backed up for 3 days: it waits for the backups of Gamma and Delta to finish",
		},
		{
			name: "which is not why where it does not wait for them",
			runs: []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			full: "the backups of Gamma and Delta",
			want: health.Fail,
			here: "Alpha has not been backed up for 3 days",
		},
		{
			name:   "a source whose drive is unplugged is reported once it has been gone two days",
			runs:   []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			absent: []string{"a"},
			want:   health.Fail, mention: "\nAlpha has not been on this PC for 3 days, so it is not backed up",
			here: `Alpha: D:\Alpha not on disk for 3 days, so not backed up`,
		},
		{
			name:   "an unplugged drive is not news on its first day",
			runs:   []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 20*time.Hour, history.OutcomeSuccess)},
			absent: []string{"a"},
			want:   health.Success,
		},
		{
			name: "a path missing since the source was added is timed from its first run",
			runs: []history.Run{
				{SourceID: "a", Started: now.Add(-time.Hour), Action: history.ActionBackup, Outcome: history.OutcomePartial, Missing: []string{`E:\Media`}},
				run("b", time.Hour, history.OutcomeSuccess),
				{SourceID: "a", Started: now.Add(-10 * time.Hour), Action: history.ActionBackup, Outcome: history.OutcomePartial, Missing: []string{`E:\Media`}},
			},
			want: health.Success,
		},
		{
			// It was reported as healthy until the warm-up was over. A PC that is on for an
			// hour at a time never got there, and stayed healthy for as long as it was.
			name:   "warm-up holds back new lateness, and calls nothing healthy meanwhile",
			runs:   []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 60*24*time.Hour, history.OutcomeSuccess)},
			uptime: time.Hour,
			want:   health.Wait,
		},
		{
			name: "what is wrong besides is reported at once",
			runs: []history.Run{run("a", 72*time.Hour, history.OutcomeSuccess),
				failed("b", "Theirs", time.Hour), failed("b", "Theirs", 7*time.Hour)},
			uptime:  10 * time.Minute,
			want:    health.Fail,
			mention: "1 of 2 scheduled folders needs attention\nBeta failed 2 times in a row",
		},
		{
			name:   "but not lateness already reported, so a restart does not flap the monitor",
			runs:   []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			uptime: 10 * time.Minute,
			raised: []string{"a:stale"},
			want:   health.Fail, mention: "Alpha has not been backed up for 3 days",
		},
		{
			name: "all fine",
			runs: []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 8*time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			// The old per-run pings flipped the check down here, then up again
			// when the next source succeeded a minute later.
			name: "one failure is a blip, not an alert",
			runs: []history.Run{run("b", time.Minute, history.OutcomeSuccess), run("a", 2*time.Minute, history.OutcomeFailed), run("a", 24*time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			name:    "two failures in a row",
			runs:    []history.Run{run("a", time.Minute, history.OutcomeFailed), run("b", 2*time.Minute, history.OutcomeSuccess), run("a", 31*time.Minute, history.OutcomeFailed)},
			want:    health.Fail,
			mention: "\nAlpha failed 2 times in a row, last at Mon 11:59",
			here:    "Alpha failed 2 times in a row, last at Mon 11:59: boom",
		},
		{
			name: "a success between failures breaks the streak",
			runs: []history.Run{run("a", time.Minute, history.OutcomeFailed), run("a", time.Hour, history.OutcomeSuccess), run("a", 2*time.Hour, history.OutcomeFailed), run("b", time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			name: "cancelled runs neither fail nor break a streak",
			runs: []history.Run{run("a", time.Minute, history.OutcomeFailed), run("a", 10*time.Minute, history.OutcomeCancelled), run("a", 40*time.Minute, history.OutcomeFailed), run("b", time.Hour, history.OutcomeSuccess)},
			want: health.Fail,
		},
		{
			name:    "stale source",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			want:    health.Fail,
			mention: "Alpha has not been backed up for 3 days",
		},
		{
			name:   "stale is held back right after launch",
			runs:   []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 72*time.Hour, history.OutcomeSuccess)},
			uptime: 10 * time.Minute,
			want:   health.Wait,
		},
		{
			name: "a future-dated run does not hide the real ones",
			runs: []history.Run{run("a", -30*24*time.Hour, history.OutcomeFailed), run("a", -29*24*time.Hour, history.OutcomeFailed), run("b", time.Hour, history.OutcomeSuccess), run("a", 8*time.Hour, history.OutcomeSuccess)},
			want: health.Success,
		},
		{
			name: "a path missing for a day is not yet news",
			runs: []history.Run{
				{SourceID: "a", Started: now.Add(-time.Hour), Action: history.ActionBackup, Outcome: history.OutcomePartial, Missing: []string{`E:\Media`}},
				run("b", time.Hour, history.OutcomeSuccess),
				run("a", 24*time.Hour, history.OutcomeSuccess),
			},
			want: health.Success,
		},
		{
			name: "a path missing for three days is",
			runs: []history.Run{
				{SourceID: "a", Started: now.Add(-time.Hour), Action: history.ActionBackup, Outcome: history.OutcomePartial, Missing: []string{`E:\Media`}},
				run("b", time.Hour, history.OutcomeSuccess),
				run("a", 72*time.Hour, history.OutcomeSuccess),
			},
			want:    health.Fail,
			mention: "\nSome of Alpha has not been on this PC for 3 days, so it is not backed up",
			here:    `Alpha: E:\Media not on disk for 3 days, so not backed up`,
		},
		{
			name:    "never backed up",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess)},
			want:    health.Fail,
			mention: "Alpha has never been backed up",
		},
		{
			name:    "refused for over an hour",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 8*time.Hour, history.OutcomeSuccess)},
			refused: map[history.Place]refusal{{Source: "a", Repo: "Theirs"}: {at: now.Add(-90 * time.Minute), why: "no password"}},
			want:    health.Fail,
			mention: "\nAlpha has not been able to start for 2 hours",
			here:    "Alpha has not been able to start for 2 hours: no password",
		},
		{
			name:    "a fresh refusal is not reported yet",
			runs:    []history.Run{run("b", time.Hour, history.OutcomeSuccess), run("a", 8*time.Hour, history.OutcomeSuccess)},
			refused: map[history.Place]refusal{{Source: "a", Repo: "Theirs"}: {at: now.Add(-5 * time.Minute), why: "no password"}},
			want:    health.Success,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			uptime := c.uptime
			if uptime == 0 {
				uptime = up
			}
			set := func(ids []string) map[string]bool {
				m := map[string]bool{}
				for _, id := range ids {
					m[id] = true
				}
				return m
			}
			there := func(ids []string) map[history.Place]bool {
				m := map[history.Place]bool{}
				for _, id := range ids {
					m[history.Place{Source: id, Repo: "Theirs"}] = true
				}
				return m
			}
			since := map[string]time.Time{}
			for id, d := range c.known {
				since[id] = now.Add(-d)
			}
			got, msg, problems := assessHealth([]config.Source{a, b}, c.runs, healthInput{
				now: now, uptime: uptime, refused: c.refused, since: since,
				raised: set(c.raised), running: there(c.running), absent: set(c.absent), unplaced: set(c.unplaced),
				full: map[string]string{"Theirs": c.full}, waiting: there(c.waiting), damaged: c.damaged, lost: c.lost, orphaned: c.orphaned,
				stopped: map[string]StoppedStorage{c.shut.Name: c.shut}, idle: c.idle,
			})
			if got != c.want {
				t.Fatalf("got %v, want %v: %s", got, c.want, msg)
			}
			if !strings.Contains(msg, c.mention) {
				t.Fatalf("message %q does not mention %q", msg, c.mention)
			}
			// It is kept by a service somewhere else, and mailed.
			for _, private := range []string{`\`, "boom", "Cat", "No such host", "password"} {
				if strings.Contains(msg, private) {
					t.Errorf("the monitor is told of %q: %s", private, msg)
				}
			}
			if c.here != "" && !slices.ContainsFunc(problems, func(p problem) bool { return p.text == c.here }) {
				t.Errorf("this PC does not say %q: %+v", c.here, problems)
			}
			// The tray says at once what the monitor is not told yet.
			healthy, says := trayVerdict(&config.Config{Repos: []config.Repo{{Name: "Theirs"}}}, got, problems)
			alarm := slices.ContainsFunc(problems, func(p problem) bool { return !p.mild })
			if healthy != (got == health.Success) || healthy == alarm || healthy && (says == "") != (len(problems) == 0) {
				t.Errorf("the tray: healthy %v, %q, with %+v", healthy, says, problems)
			}
			if got == health.Wait && says != problems[0].text {
				t.Errorf("the tray says %q, and what is late is %+v", says, problems)
			}
		})
	}
}

// A folder that goes to two storages is in trouble when neither has a good backup of
// it. Otherwise the trouble is with one of the storages, and it is one problem however
// many folders go there: a drive that fails would else be one for each of them.
func TestTheMonitorOfFoldersInTwoStorages(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local)
	const day = 24 * time.Hour
	a := config.Source{ID: "a", Name: "Alpha", Schedule: "04:00", Paths: []string{`D:\Alpha`}, Repo: "Box", Also: []string{"USB"}}
	b := config.Source{ID: "b", Name: "Beta", Schedule: "04:00", Paths: []string{`D:\Beta`}, Repo: "Box", Also: []string{"USB"}}
	run := func(id, repo string, ago time.Duration, o history.Outcome) history.Run {
		return history.Run{SourceID: id, Repo: repo, Started: now.Add(-ago), Action: history.ActionBackup, Outcome: o, ErrorMessage: "boom."}
	}
	good := func(id, repo string, ago time.Duration) history.Run {
		return run(id, repo, ago, history.OutcomeSuccess)
	}
	bad := func(id, repo string, ago time.Duration) history.Run { return run(id, repo, ago, history.OutcomeFailed) }
	away := func(id, repo string, ago time.Duration) history.Run {
		r := bad(id, repo, ago)
		r.ErrorMessage = "The storage could not be found on the network."
		return r
	}
	partly := func(id, repo string, ago time.Duration) history.Run {
		r := run(id, repo, ago, history.OutcomePartial)
		r.ErrorCount = 1
		return r
	}
	without := func(id, repo string, ago time.Duration) history.Run {
		r := partly(id, repo, ago)
		r.Missing = []string{`E:\Card`}
		return r
	}
	stopped := func(id, repo string, ago time.Duration) history.Run {
		r := bad(id, repo, ago)
		r.Stopped = true
		return r
	}
	shut := map[string]StoppedStorage{"USB": {Name: "USB", LentBy: "Cat"}}
	everywhere := []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 2*time.Hour), good("b", "USB", 2*time.Hour)}
	at := func(id, repo string) history.Place { return history.Place{Source: id, Repo: repo} }

	for _, c := range []struct {
		name  string
		runs  []history.Run // newest first
		in    healthInput
		want  string // all that the monitor is told, or "" where nothing is wrong
		note  string // and what is worth a word all the same, if anything
		id    string
		tray  string // where that is not the number of folders
		waits bool   // so that nobody is told yet, and only the tray says so
	}{
		{name: "all of it is well", runs: everywhere},
		{
			name: "one is behind on the drive, and well in the other storage",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour), good("a", "USB", 5*day)},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 5 days",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 5 days",
		},
		{
			name: "it is one problem for both",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 4*day), good("a", "USB", 5*day)},
			want: "2 of 2 scheduled folders need attention\nAlpha has not been backed up to “USB” for 5 days. " +
				"1 more folder that goes there is behind as well",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 5 days. 1 more folder that goes there is behind as well",
		},
		{
			name:  "which waits out the warm-up",
			runs:  []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 4*day), good("a", "USB", 5*day)},
			in:    healthInput{uptime: time.Minute},
			waits: true,
			tray:  "Alpha has not been backed up to “USB” for 5 days. 1 more folder that goes there is behind as well",
		},
		{
			name: "unless it was reported before",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour), good("a", "USB", 5*day)},
			in:   healthInput{uptime: time.Minute, raised: map[string]bool{"storage behind:stale:USB": true}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 5 days",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 5 days",
		},
		{
			// A drive that is kept in a drawer is what the rule about copies asks for.
			name: "the drive is in a drawer, and has been for a while",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 20*day), good("a", "USB", 20*day)},
			in:   healthInput{unplugged: map[string]string{"USB": "the drive BACKUP"}},
		},
		{
			name: "nothing was stored on it yet",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour)},
			in:   healthInput{unplugged: map[string]string{"USB": "the drive BACKUP"}},
		},
		{
			name: "it is forgotten there",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 20*day), good("a", "USB", 34*day)},
			in:   healthInput{unplugged: map[string]string{"USB": "the drive BACKUP"}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 34 days: the drive with “USB” is not plugged in",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 34 days: the drive BACKUP is not plugged in",
		},
		{
			// It is what the folder has, and no backup is any the newer for being in a drawer.
			name: "a drive in a drawer holds the only backup that is not too old",
			runs: []history.Run{good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour), good("a", "USB", 5*day), good("a", "Box", 9*day)},
			in:   healthInput{unplugged: map[string]string{"USB": "the drive BACKUP"}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 5 days",
			id:   "a:stale",
		},
		{
			name: "neither is recent, and it goes by the newer",
			runs: []history.Run{good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour), good("a", "USB", 3*day), good("a", "Box", 5*day)},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 3 days",
			id:   "a:stale",
		},
		{
			name: "it fails there, time after time",
			runs: []history.Run{bad("a", "USB", time.Hour), good("a", "Box", time.Hour), bad("a", "USB", 2*time.Hour), good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour)},
			want: "1 of 2 scheduled folders needs attention\nAlpha's backup to “USB” failed 2 times in a row, last at Mon 11:00",
			id:   "storage behind:failing:USB",
			tray: "Alpha's backup to “USB” failed 2 times in a row, last at Mon 11:00: boom.",
		},
		{
			name: "both do, and what one says ends in a period",
			runs: []history.Run{bad("a", "USB", time.Hour), good("a", "Box", time.Hour), bad("a", "USB", 2*time.Hour), good("b", "Box", time.Hour), bad("b", "USB", 2*time.Hour), bad("b", "USB", 3*time.Hour)},
			want: "2 of 2 scheduled folders need attention\nAlpha's backup to “USB” failed 2 times in a row, last at Mon 11:00. " +
				"1 more folder that goes there is behind as well",
			id:   "storage behind:failing:USB",
			tray: "Alpha's backup to “USB” failed 2 times in a row, last at Mon 11:00: boom. 1 more folder that goes there is behind as well",
		},
		{
			// One success in a row of failures ended it, and it may have been the other storage's.
			name: "one storage's failures are not broken off by what went well in the other",
			runs: []history.Run{bad("a", "USB", time.Hour), good("a", "Box", 90*time.Minute), bad("a", "USB", 2*time.Hour), good("a", "USB", 26*time.Hour),
				good("b", "Box", time.Hour), good("b", "USB", 2*time.Hour)},
			want: "1 of 2 scheduled folders needs attention\nAlpha's backup to “USB” failed 2 times in a row, last at Mon 11:00",
			id:   "storage behind:failing:USB",
			tray: "Alpha's backup to “USB” failed 2 times in a row, last at Mon 11:00: boom.",
		},
		{
			name: "it was refused in one",
			runs: everywhere,
			in:   healthInput{refused: map[history.Place]refusal{at("b", "USB"): {at: now.Add(-2 * time.Hour), why: "USB needs its password"}}},
			want: "1 of 2 scheduled folders needs attention\nBeta's backup to “USB” has not been able to start for 2 hours",
			id:   "storage behind:refused:USB",
			tray: "Beta's backup to “USB” has not been able to start for 2 hours: USB needs its password",
		},
		{
			name: "the second copy was asked for just now, and none is made yet",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour)},
			in:   healthInput{running: map[history.Place]bool{at("a", "USB"): true}, full: map[string]string{"USB": "a restore"}},
			note: "Alpha is being backed up to “USB”, and has no complete backup there yet. 1 more folder that goes there is behind as well",
		},
		{
			name: "it waits for its turn there",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 9*day), good("b", "USB", time.Hour)},
			in:   healthInput{full: map[string]string{"USB": "the backup of Gamma"}, waiting: map[history.Place]bool{at("a", "USB"): true}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 9 days: it waits for the backup of Gamma to finish",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 9 days: it waits for the backup of Gamma to finish",
		},
		{
			// Somebody did just what they should, and it takes a while until all of them had their turn.
			name: "the drive is back since an hour ago, after twelve days in a drawer",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 12*day), good("b", "USB", time.Minute)},
			in: healthInput{full: map[string]string{"USB": "the backup of Gamma"}, waiting: map[history.Place]bool{at("a", "USB"): true},
				since: map[string]time.Time{"storage behind:stale:USB": now.Add(-time.Hour)}},
			note: "Alpha has not been backed up to “USB” for 12 days: it waits for the backup of Gamma to finish",
		},
		{
			// A card that was not in, that one time, is no reason to say nothing of it ever again.
			name: "the last backup to the drive was without part of the folder, and is old",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", time.Hour),
				without("a", "USB", 40*day), good("a", "USB", 41*day)},
			in:   healthInput{unplugged: map[string]string{"USB": "the drive BACKUP"}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 40 days: the drive with “USB” is not plugged in",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 40 days: the drive BACKUP is not plugged in",
		},
		{
			// It has had none in either, and what the first one waits for is not all there is to say.
			name: "it waits in one of them, and the drive is not here",
			runs: []history.Run{good("b", "Box", time.Hour), good("b", "USB", time.Hour), good("a", "USB", 9*day), good("a", "Box", 9*day)},
			in: healthInput{full: map[string]string{"Box": "the backup of Gamma"}, waiting: map[history.Place]bool{at("a", "Box"): true},
				unplugged: map[string]string{"USB": "the drive BACKUP"}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 9 days: it waits for the backup of Gamma to finish",
			id:   "a:stale",
		},
		{
			name: "one is being caught up there, and the other isn't",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 9*day), good("b", "USB", 5*day)},
			in:   healthInput{running: map[history.Place]bool{at("a", "USB"): true}},
			want: "2 of 2 scheduled folders need attention\nBeta has not been backed up to “USB” for 5 days. " +
				"1 more folder that goes there is behind as well",
			id:   "storage behind:stale:USB",
			tray: "Beta has not been backed up to “USB” for 5 days. 1 more folder that goes there is behind as well",
		},
		{
			name: "a backup that runs is the source's, whichever storage it goes to",
			runs: []history.Run{good("b", "Box", time.Hour), good("b", "USB", time.Hour), good("a", "USB", 5*day), good("a", "Box", 9*day)},
			in:   healthInput{running: map[history.Place]bool{at("a", "Box"): true}},
			note: "Alpha is being backed up, and its last complete backup is 5 days old",
		},
		{
			// Somebody has their laptop with them, and the NAS is at home.
			name: "the NAS gives no answer, and has not since some days ago",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 3*day), good("b", "USB", 6*day)},
			in:   healthInput{silent: map[string]bool{"USB": true}},
		},
		{
			// Spareshelf was started again since, and has had no reason to ask for it.
			name: "which only the last try says",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), away("a", "USB", 2*day), away("b", "USB", 2*day),
				good("a", "USB", 3*day), good("b", "USB", 6*day)},
		},
		{
			name: "but not once there was one that got through",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", time.Hour), good("a", "USB", 3*day), away("a", "USB", 4*day)},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 3 days",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 3 days",
		},
		{
			name: "for more than a week is too long",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("a", "USB", 8*day), good("b", "USB", 6*day)},
			in:   healthInput{silent: map[string]bool{"USB": true}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up to “USB” for 8 days: “USB” gives no answer",
			id:   "storage behind:stale:USB",
			tray: "Alpha has not been backed up to “USB” for 8 days: “USB” gives no answer",
		},
		{
			name: "it has never had anything, which counts from when that was first known",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 6*day)},
			in:   healthInput{silent: map[string]bool{"USB": true}, since: map[string]time.Time{"storage behind:stale:USB": now.Add(-6 * day)}},
			note: "Alpha has never been backed up to “USB”: “USB” gives no answer",
		},
		{
			name: "so for no more than a week either",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", 6*day)},
			in:   healthInput{silent: map[string]bool{"USB": true}, since: map[string]time.Time{"storage behind:stale:USB": now.Add(-7 * day)}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has never been backed up to “USB”: “USB” gives no answer",
			id:   "storage behind:stale:USB",
			tray: "Alpha has never been backed up to “USB”: “USB” gives no answer",
		},
		{
			// No other one is any the better for it.
			name: "without a good one in the other it is late as ever",
			runs: []history.Run{good("b", "Box", time.Hour), good("b", "USB", time.Hour), good("a", "USB", 3*day), good("a", "Box", 9*day)},
			in:   healthInput{silent: map[string]bool{"USB": true}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 3 days",
			id:   "a:stale",
		},
		{
			name: "every backup leaves something out, in one storage as in the other",
			runs: []history.Run{partly("a", "Box", time.Hour), partly("a", "USB", 2*time.Hour), good("b", "Box", time.Hour), good("b", "USB", time.Hour),
				partly("a", "Box", 5*day), partly("a", "USB", 7*day)},
			note: "Some files in Alpha have been left out of every backup since 9 December",
		},
		{
			name: "one of them has it all",
			runs: []history.Run{partly("a", "Box", time.Hour), good("a", "USB", 2*time.Hour), good("b", "Box", time.Hour), good("b", "USB", time.Hour),
				partly("a", "Box", 5*day), partly("a", "USB", 7*day)},
		},
		{
			name: "nor is it on its way",
			runs: []history.Run{good("a", "Box", time.Hour), good("b", "Box", time.Hour), good("b", "USB", time.Hour)},
			want: "1 of 2 scheduled folders needs attention\nAlpha has never been backed up to “USB”",
			id:   "storage behind:stale:USB",
			tray: "Alpha has never been backed up to “USB”",
		},
		{
			// The storage is not what is wrong.
			name: "the folder is not on this PC, and both backups are as old as that",
			runs: []history.Run{good("a", "Box", 3*day), good("a", "USB", 5*day), good("b", "Box", time.Hour), good("b", "USB", time.Hour)},
			in:   healthInput{absent: map[string]bool{"a": true}},
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been on this PC for 3 days, so it is not backed up",
			id:   "a:missing",
		},
		{
			name: "it has not been there since yesterday, and the drive is behind by more",
			runs: []history.Run{good("a", "Box", day), good("a", "USB", 5*day), good("b", "Box", time.Hour), good("b", "USB", time.Hour)},
			in:   healthInput{absent: map[string]bool{"a": true}},
		},
		{
			name: "the owner of one of them stopped it",
			runs: []history.Run{stopped("a", "USB", time.Hour), stopped("b", "USB", time.Hour), good("a", "Box", time.Hour), good("b", "Box", time.Hour)},
			in:   healthInput{stopped: shut},
			want: "2 of 2 scheduled folders need attention\n“USB” was stopped by its owner, so its folders go only to your other storage now",
			id:   "storage stopped:USB",
			tray: "Cat has stopped “USB”, so its folders go only to your other storage now",
		},
		{
			name: "and one of the folders has nothing else",
			runs: []history.Run{stopped("a", "USB", time.Hour), stopped("b", "USB", time.Hour), good("a", "Box", time.Hour), good("b", "Box", 5*day)},
			in:   healthInput{stopped: shut},
			want: "2 of 2 scheduled folders need attention\nBeta has not been backed up for 5 days\n" +
				"“USB” was stopped by its owner, so some of its folders are no longer backed up",
			id:   "b:stale",
			tray: "Cat has stopped “USB”, so some of its folders are no longer backed up",
		},
		{
			name: "they opened it again, and it is up to date in the other one meanwhile",
			runs: []history.Run{stopped("a", "USB", time.Hour), stopped("a", "USB", day), good("a", "Box", time.Hour), good("a", "USB", 5*day),
				good("b", "Box", time.Hour), good("b", "USB", time.Hour)},
			note: "Alpha has not been backed up to “USB” for 5 days",
		},
		{
			// From before a run said where it was, or from storage that it does not go to any more.
			name: "a backup somewhere else, and one that does not say where, count for both",
			runs: []history.Run{good("a", "", time.Hour), good("b", "Old", time.Hour)},
		},
		{
			name: "but what went wrong there for neither",
			runs: append([]history.Run{bad("a", "Old", time.Minute), bad("a", "Old", 2*time.Minute)}, everywhere...),
		},
		{
			name: "nor is it a backup in the drive that took the place of the old one",
			runs: append([]history.Run{good("a", "Old", time.Minute), good("a", "Box", time.Hour)}, everywhere[1], everywhere[3]),
			want: "1 of 2 scheduled folders needs attention\nAlpha has never been backed up to “USB”",
			id:   "storage behind:stale:USB",
			tray: "Alpha has never been backed up to “USB”",
		},
		{
			name: "it is all there is, and is getting old",
			runs: append([]history.Run{good("a", "Old", 5*day), bad("a", "Box", time.Hour)}, everywhere[1], everywhere[3]),
			want: "1 of 2 scheduled folders needs attention\nAlpha has not been backed up for 5 days",
			id:   "a:stale",
		},
		{
			// What it had there is good until it is due again.
			name: "it failed where it was, which is why it was moved",
			runs: append([]history.Run{bad("a", "Old", time.Minute), bad("a", "Old", 2*time.Minute), good("a", "Old", 5*time.Hour)},
				everywhere[1], everywhere[3]),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := c.in
			in.now = now
			if in.uptime == 0 {
				in.uptime = 3 * time.Hour
			}
			if in.since == nil {
				in.since = map[string]time.Time{"storage behind:stale:USB": now.Add(-day)}
			}
			slices.SortStableFunc(c.runs, func(x, y history.Run) int { return y.Started.Compare(x.Started) })
			got, msg, problems := assessHealth([]config.Source{a, b}, c.runs, in)
			switch {
			case c.waits:
				if got != health.Wait || len(problems) != 1 || !problems[0].waits {
					t.Errorf("got %s, %q, with %+v", resultName(got), msg, problems)
				}
			case c.want == "":
				if got != health.Success {
					t.Errorf("something is wrong: %s", msg)
				}
				if _, note, _ := strings.Cut(msg, "\n"); note != c.note {
					t.Errorf("the monitor is told %q besides, not %q", note, c.note)
				}
				if well, says := trayVerdict(&config.Config{Repos: []config.Repo{{Name: "Box"}}}, got, problems); !well || says != c.note {
					t.Errorf("the tray says %v, %q; want %q", well, says, c.note)
				}
				return
			default:
				if got != health.Fail || msg != c.want {
					t.Errorf("got %v, %q\nwant %q", got, msg, c.want)
				}
				if len(problems) == 0 || problems[0].id != c.id {
					t.Errorf("the problems are %+v, not %s", problems, c.id)
				}
			}
			tray := c.tray
			if tray == "" {
				tray = "1 folder needs attention"
			}
			if well, says := trayVerdict(&config.Config{Repos: []config.Repo{{Name: "Box"}}}, got, problems); well || says != tray {
				t.Errorf("the tray says %v, %q\nwant %q", well, says, tray)
			}
		})
	}
}

// A backup counts for as long as it is there. Another PC with the same storage can delete
// it, or whoever sets a NAS back to what it was a week ago, and the monitor said that all was
// healthy, for as long as nothing in the folder changed.
func TestTheMonitorOfBackupsThatAreGone(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local)
	const day = 24 * time.Hour
	letters := config.Source{ID: "letters", Name: "Letters", Schedule: "04:00", Paths: []string{`D:\Letters`}, Repo: "NAS"}
	photos := config.Source{ID: "photos", Name: "Photos", Schedule: "04:00", Paths: []string{`D:\Photos`}, Repo: "NAS"}
	films := config.Source{ID: "films", Name: "Films", Paths: []string{`D:\Films`}, Repo: "NAS"}
	twice := letters
	twice.Also = []string{"USB"}

	backup := func(id, repo string, ago time.Duration) history.Run {
		return history.Run{Action: history.ActionBackup, Started: now.Add(-ago), SourceID: id, Repo: repo, Outcome: history.OutcomeSuccess, SnapshotID: "a"}
	}
	// deleted is a deletion here, and found one that turned out. left is how old the newest
	// backup is that is still there, or 0 with none.
	deleted := func(id, repo string, ago, left time.Duration) history.Run {
		r := history.Run{Action: history.ActionDelete, Started: now.Add(-ago), SourceID: id, Repo: repo, Outcome: history.OutcomeSuccess, Emptied: left == 0}
		if left > 0 {
			r.Left = now.Add(-left)
		}
		return r
	}
	found := func(id, repo string, ago, left time.Duration) history.Run {
		r := deleted(id, repo, ago, left)
		r.Found, r.SnapshotID = r.Started, "a"
		return r
	}
	const gone, notHere = " are gone from “NAS”", ", and Spareshelf on this PC didn't delete them"

	for _, c := range []struct {
		name    string
		folder  config.Source
		runs    []history.Run
		in      healthInput
		want    string // all that the monitor is told, or "" where nothing is wrong
		note    string // and what is worth a word all the same
		id      string
		tray    string // where that is not the number of folders
		silent  bool   // nobody is told of the note
		running bool
	}{
		{
			name: "all of one folder's",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), found("letters", "NAS", time.Hour, 0)},
			want: "1 of 2 scheduled folders needs attention\nAll backups of Letters" + gone + notHere,
			id:   "backups gone:NAS", tray: "All backups of Letters" + gone + notHere,
		},
		{
			name: "it does not wait, nor for the new one to be done",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), found("letters", "NAS", time.Hour, 0)},
			in:   healthInput{uptime: time.Minute}, running: true,
			want: "1 of 2 scheduled folders needs attention\nAll backups of Letters" + gone + notHere,
			id:   "backups gone:NAS", tray: "All backups of Letters" + gone + notHere,
		},
		{
			name: "once that is, all is well",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), found("letters", "NAS", time.Hour, 0), backup("letters", "NAS", time.Minute)},
		},
		{
			name: "it is one problem for all the folders",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), backup("films", "NAS", 90*day), found("letters", "NAS", time.Hour, 0),
				found("photos", "NAS", time.Hour, 0), found("films", "NAS", time.Hour, 0)},
			want: "2 of 2 scheduled folders need attention\nAll backups of Letters, Photos and Films" + gone + notHere,
			id:   "backups gone:NAS", tray: "All backups of Letters, Photos and Films" + gone + notHere,
		},
		{
			name: "of a folder that is only backed up by hand it is worth a word",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), backup("films", "NAS", 90*day), found("films", "NAS", time.Hour, 0)},
			note: "All backups of Films" + gone + notHere,
			id:   "backups gone:NAS:note",
		},
		{
			name: "there is an older one",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), backup("letters", "NAS", 5*day), found("letters", "NAS", time.Hour, 5*day)},
			note: "The newest backups of Letters" + gone + notHere,
			id:   "newest backups gone:NAS:note",
		},
		{
			name: "and there has been no new one since",
			runs: []history.Run{backup("letters", "NAS", 4*day), backup("letters", "NAS", 8*day), found("letters", "NAS", 3*day, 8*day)},
			want: "1 of 2 scheduled folders needs attention\nLetters has not been backed up for 8 days\nThe newest backups of Letters" + gone + notHere,
			id:   "letters:stale",
		},
		{
			name: "in one of two storages", folder: twice,
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), backup("letters", "USB", 8*time.Hour), found("letters", "NAS", time.Hour, 0)},
			want: "1 of 2 scheduled folders needs attention\nAll backups of Letters" + gone + notHere,
			id:   "backups gone:NAS", tray: "All backups of Letters" + gone + notHere,
		},
		{
			name: "where it went before",
			runs: []history.Run{backup("letters", "Old", 8*time.Hour), found("letters", "Old", time.Hour, 0)},
			note: "Letters has had no backup for 1 hour, since its backups were deleted",
			id:   "letters:deleted", silent: true,
		},
		{
			// It was well by what had run, and that was all deleted.
			name: "deleted here",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour), deleted("letters", "NAS", time.Hour, 0)},
			note: "Letters has had no backup for 1 hour, since its backups were deleted",
			id:   "letters:deleted", silent: true,
		},
		{
			name: "and not backed up again for days",
			runs: []history.Run{backup("letters", "NAS", 4*day), deleted("letters", "NAS", 3*day, 0)},
			want: "1 of 2 scheduled folders needs attention\nLetters has had no backup for 3 days, since its backups were deleted",
			id:   "letters:deleted",
		},
		{
			name: "the first new one is running", running: true,
			runs: []history.Run{backup("letters", "NAS", 4*day), deleted("letters", "NAS", 3*day, 0)},
			note: "Letters is being backed up, and has no complete backup yet",
			id:   "letters:deleted", silent: true,
		},
		{
			name: "in one of two storages, by its owner", folder: twice,
			runs: []history.Run{backup("letters", "NAS", 4*day), backup("letters", "USB", 8*time.Hour), deleted("letters", "NAS", 3*day, 0)},
			want: "1 of 2 scheduled folders needs attention\nLetters has had no backup in “NAS” for 3 days, since its backups there were deleted",
			id:   "storage behind:deleted:NAS", tray: "Letters has had no backup in “NAS” for 3 days, since its backups there were deleted",
		},
		{
			name: "an archive, and nothing else has it",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour)},
			in:   healthInput{archives: []LostArchive{{ID: "old", Name: "Old", From: []LostFrom{{Repo: "NAS"}, {Repo: "USB"}}}}},
			want: "The storage needs attention\nThe archive of Old is not in “NAS” and “USB” any more, and neither is an older backup of it",
			id:   "archive gone:old", tray: "The archive of Old is not in “NAS” and “USB” any more, and neither is an older backup of it",
		},
		{
			name: "there is an older backup of it",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour)},
			in:   healthInput{archives: []LostArchive{{ID: "old", Name: "Old", From: []LostFrom{{Repo: "NAS", When: "1 Sep 2026, 12:00"}}}}},
			note: "The archive of Old is not in “NAS” any more. What is left of it is an older backup",
			id:   "archive gone:old:note",
		},
		{
			name: "other storage has it",
			runs: []history.Run{backup("letters", "NAS", 8*time.Hour)},
			in:   healthInput{archives: []LostArchive{{ID: "old", Name: "Old", From: []LostFrom{{Repo: "NAS"}}, In: []string{"USB"}}}},
			note: "The archive of Old is not in “NAS” any more. It is still in “USB”",
			id:   "archive gone:old:note",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			folder := c.folder
			if folder.ID == "" {
				folder = letters
			}
			runs, in := append(slices.Clone(c.runs), backup("photos", "NAS", 8*time.Hour)), c.in
			slices.SortStableFunc(runs, func(x, y history.Run) int { return y.Started.Compare(x.Started) })
			in.now, in.idle = now, []config.Source{films}
			in.uptime = cmp.Or(in.uptime, 3*time.Hour)
			if c.running {
				in.running = map[history.Place]bool{{Source: "letters", Repo: "NAS"}: true}
			}
			got, msg, problems := assessHealth([]config.Source{folder, photos}, runs, in)
			well, says := trayVerdict(&config.Config{Repos: []config.Repo{{Name: "NAS"}}}, got, problems)
			if c.want == "" {
				if _, note, _ := strings.Cut(msg, "\n"); got != health.Success || note != c.note || !well || says != c.note {
					t.Fatalf("got %s, %q, and in the tray %v, %q\nwant nothing but %q", resultName(got), msg, well, says, c.note)
				}
				if c.note != "" && (len(problems) != 1 || problems[0].id != c.id || problems[0].aloud == c.silent) {
					t.Errorf("the problems are %+v, want %s", problems, c.id)
				}
				return
			}
			if got != health.Fail || msg != c.want || problems[0].id != c.id {
				t.Errorf("got %s, %q, %+v\nwant %s, %q", resultName(got), msg, problems, c.id, c.want)
			}
			if tray := cmp.Or(c.tray, "1 folder needs attention"); well || says != tray {
				t.Errorf("the tray says %v, %q\nwant %q", well, says, tray)
			}
		})
	}
}

func TestAnnounceRaisesEachProblemOnce(t *testing.T) {
	var raised []string
	old := raise
	raise = func(title, body string) { raised = append(raised, title+": "+body) }
	defer func() { raise = old }()

	h := &heartbeat{}
	a := problem{id: "a:failing", text: "Alpha failed"}
	b := problem{id: "b:stale", text: "Beta is late"}

	h.announce([]problem{a})
	h.announce([]problem{a})
	if len(raised) != 1 {
		t.Fatalf("raised %d notifications for one lasting problem: %q", len(raised), raised)
	}
	h.announce([]problem{a, b})
	if len(raised) != 2 || !strings.Contains(raised[1], "Beta") || strings.Contains(raised[1], "Alpha") {
		t.Fatalf("a second problem should raise only itself: %q", raised)
	}
	h.announce(nil)
	h.announce([]problem{a})
	if len(raised) != 3 {
		t.Fatalf("a problem that cleared and came back should be raised again: %q", raised)
	}
}

// What is only worth a word is no alarm, and what becomes one is news then.
func TestAnnounceKeepsAWordApartFromAnAlarm(t *testing.T) {
	var raised []string
	old := raise
	raise = func(title, body string) { raised = append(raised, title+": "+body) }
	defer func() { raise = old }()
	said := func(when string, want ...string) {
		t.Helper()
		if !slices.Equal(raised, want) {
			t.Errorf("%s it was to say %q, not %q", when, want, raised)
		}
		raised = nil
	}

	known := time.Now().Add(-48 * time.Hour)
	h := &heartbeat{waited: map[string]time.Duration{"a:stale": time.Hour}, since: map[string]time.Time{"a:stale": known}}
	first := problem{id: "a:stale", text: "Alpha is being backed up, and has no complete backup yet", mild: true}
	left := problem{id: "b:left out", text: "Some files in Beta have been left out", mild: true, aloud: true}
	h.announce([]problem{first})
	said("of a first backup that is on its way")
	h.announce([]problem{first, left})
	said("of files that are in no backup", "Worth a look: Some files in Beta have been left out")
	h.announce([]problem{first, left})
	said("a second time")
	if h.waited["a:stale"] != time.Hour || !h.since["a:stale"].Equal(known) || h.notified["a:stale"] || !h.notified["b:left out"] {
		t.Errorf("it knows %v, %v and %v", h.waited, h.since, h.notified)
	}

	late := problem{id: "a:stale", text: "Alpha has never been backed up"}
	h.announce([]problem{late, left})
	said("once it is one", "Backup problem: Alpha has never been backed up")
	// Tried again, it is on its way, and it is no news when that comes to nothing.
	h.announce([]problem{first, left})
	h.announce([]problem{late, left})
	said("after another try")
	h.announce([]problem{late, left, {id: "c:stale", text: "Gamma is late"}, {id: "d:left out", text: "Some files in Delta have been left out", mild: true, aloud: true}})
	said("of both at once", "2 backup problems: Gamma is late\nSome files in Delta have been left out")
	h.announce(nil)
	if len(h.since)+len(h.waited)+len(h.notified) != 0 {
		t.Errorf("with nothing wrong any more it knows %v, %v and %v", h.since, h.waited, h.notified)
	}
}

// switchedOn is the PC that was switched on this long ago, and what comes of it by now.
func switchedOn(t *testing.T, a *App, state string, ago time.Duration) (res health.Result, msg string, h *heartbeat) {
	t.Helper()
	h = &heartbeat{app: a, started: time.Now().Add(-ago), statePath: state}
	h.loadRaised()
	res, msg, problems := h.assessNow(settings(t, a))
	h.announce(problems)
	return res, msg, h
}

// A first backup is given two weeks to get done. It was as healthy as any other for ever where
// it never does: each evening it began, and the PC went off before the end.
func TestABackupThatNeverGetsDoneIsNewsInTheEnd(t *testing.T) {
	var raised []string
	old := raise
	raise = func(_, body string) { raised = append(raised, body) }
	defer func() { raise = old }()

	a, _ := freshPC(t, "Letters")
	nobodyLooks()
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, state := configIDFor(t, a, "Letters"), filepath.Join(t.TempDir(), "heartbeat.json")
	if _, msg, _ := switchedOn(t, a, state, 3*time.Hour); msg != "Spareshelf is running; no folder has a schedule" {
		t.Errorf("before it had a schedule: %q", msg)
	}
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "04:00"; return nil }); err != nil {
		t.Fatal(err)
	}
	record := func(ago time.Duration, o history.Outcome) {
		recordRun(history.Run{Started: time.Now().Add(-ago), Action: history.ActionBackup, SourceID: letters, Repo: "Here", Outcome: o})
	}
	// It ran for hours, and is tried again half an hour after its end.
	recordRun(history.Run{Started: time.Now().Add(-190 * time.Minute), Duration: 180 * time.Minute, Action: history.ActionBackup,
		SourceID: letters, Repo: "Here", Outcome: history.OutcomeFailed})
	word := "\nLetters has never been backed up successfully"
	for range 2 {
		if res, msg, _ := switchedOn(t, a, state, 3*time.Hour); res != health.Success || !strings.HasSuffix(msg, word) {
			t.Errorf("on its first evening: %s, %q", resultName(res), msg)
		}
	}
	// So long ago is since when it has been known, by what was written down.
	known := func(ago time.Duration) {
		t.Helper()
		var f heartbeatFile
		b, err := os.ReadFile(state)
		if err == nil {
			err = json.Unmarshal(b, &f)
		}
		if at := f.Since[letters+":stale"]; err != nil || at.IsZero() || time.Since(at) > time.Hour {
			t.Fatalf("%v: it is written down as known since %v", err, at)
		}
		f.Since[letters+":stale"] = time.Now().Add(-ago)
		if b, err = json.Marshal(f); err == nil {
			err = os.WriteFile(state, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	known(13 * 24 * time.Hour)
	if res, msg, _ := switchedOn(t, a, state, 3*time.Hour); res != health.Success || !strings.HasSuffix(msg, word) || raised != nil {
		t.Errorf("after 13 days: %s, %q, %q", resultName(res), msg, raised)
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	switchedOn(t, a, state, 3*time.Hour)
	known(14 * 24 * time.Hour)
	for range 2 {
		if res, msg, _ := switchedOn(t, a, state, 3*time.Hour); res != health.Fail || !strings.HasSuffix(msg, word) {
			t.Errorf("after 14 days: %s, %q", resultName(res), msg)
		}
	}
	if len(raised) != 1 || raised[0] != strings.TrimSpace(word) {
		t.Errorf("it was to be news once: %q", raised)
	}

	// The next time has two weeks of its own.
	record(time.Minute, history.OutcomeSuccess)
	if res, _, h := switchedOn(t, a, state, 3*time.Hour); res != health.Success || len(h.since) != 0 {
		t.Errorf("once there is one: %s, known since %v", resultName(res), h.since)
	}
}

// Another program can have the list of what was backed up open. Then nothing is known of any
// folder, and it was said of all of them that they had never been backed up.
func TestAHistoryThatCannotBeRead(t *testing.T) {
	var raised []string
	old, wait := raise, readAgain
	raise, readAgain = func(_, body string) { raised = append(raised, body) }, 200*time.Millisecond
	defer func() { raise, readAgain = old, wait }()

	a, _ := freshPC(t, "Letters")
	nobodyLooks()
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, state := configIDFor(t, a, "Letters"), filepath.Join(t.TempDir(), "heartbeat.json")
	log, err := history.Default()
	if err == nil {
		err = a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "04:00"; return nil })
	}
	if err != nil {
		t.Fatal(err)
	}
	record := func(ago time.Duration) {
		recordRun(history.Run{Started: time.Now().Add(-ago), Action: history.ActionBackup, SourceID: letters, Repo: "Here", Outcome: history.OutcomeSuccess})
	}
	record(60 * 24 * time.Hour)
	res, _, h := switchedOn(t, a, state, 3*time.Hour)
	if res != health.Fail || len(raised) != 1 {
		t.Fatalf("at first: %s, %q", resultName(res), raised)
	}
	since := h.since[letters+":stale"]

	record(59 * 24 * time.Hour) // or it goes by what it read before
	unlock := lockAlone(t, log.Path)
	const says = "The history of your backups could not be read, so Spareshelf can't tell how they stand"
	for range 2 {
		cfg := settings(t, a)
		res, msg, problems := h.assessNow(cfg)
		if res != health.Fail || msg != says {
			t.Errorf("while it can't be read: %s, %q", resultName(res), msg)
		}
		if well, tray := trayVerdict(cfg, res, problems); well || !strings.HasPrefix(tray, says+": ") {
			t.Errorf("the tray says %v, %q", well, tray)
		}
		h.announce(problems)
	}
	if len(raised) != 2 || !strings.HasPrefix(raised[1], says+": ") {
		t.Errorf("that was to be news once: %q", raised)
	}
	unlock()
	_, _, problems := h.assessNow(settings(t, a))
	h.announce(problems)
	if len(problems) != 1 || len(raised) != 2 || h.notified[unreadableID] || !h.since[letters+":stale"].Equal(since) {
		t.Errorf("then %+v, %q; known since %v", problems, raised, h.since)
	}

	// Mostly it is done with it in a moment.
	record(58 * 24 * time.Hour)
	unlock = lockAlone(t, log.Path)
	time.AfterFunc(readAgain/4, unlock)
	if _, msg, _ := h.assessNow(settings(t, a)); !strings.HasSuffix(msg, "\nLetters has not been backed up for 58 days") {
		t.Errorf("a moment later: %q", msg)
	}
}

// Without its settings nothing is backed up. The tray went on saying "backups healthy" then, and
// only somebody who opened the window heard of it.
func TestSettingsThatCannotBeRead(t *testing.T) {
	var raised []string
	old, wait, tray := raise, readAgain, trayStatus
	raise, readAgain = func(_, body string) { raised = append(raised, body) }, 50*time.Millisecond
	trayStatus = &trayState{wake: make(chan struct{}, 1)}
	defer func() { raise, readAgain, trayStatus = old, wait, tray }()

	a, _ := freshPC(t, "Letters")
	nobodyLooks()
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters := configIDFor(t, a, "Letters")
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "04:00"; return nil }); err != nil {
		t.Fatal(err)
	}
	recordRun(history.Run{Started: time.Now().Add(-60 * 24 * time.Hour), Action: history.ActionBackup, SourceID: letters, Repo: "Here", Outcome: history.OutcomeSuccess})
	h := &heartbeat{app: a, started: time.Now().Add(-3 * time.Hour), pokeC: make(chan struct{}, 1), statePath: filepath.Join(t.TempDir(), "heartbeat.json")}
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	if h.once(); len(raised) != 1 || !strings.HasPrefix(raised[0], "Letters has not been backed up for") {
		t.Fatalf("at first: %q", raised)
	}

	p, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	mine, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	save := func(text string) {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, is := range []struct {
		what, says string
		so, over   func()
	}{
		{"from a newer Spareshelf", "nothing is backed up, because the settings are from a newer Spareshelf",
			func() { save(regexp.MustCompile(`"version": \d+`).ReplaceAllString(string(mine), `"version": 99`)) },
			func() { save(string(mine)) }},
		{"held by another program", "nothing is backed up, because the settings can't be read",
			func() { unlock := lockAlone(t, p); t.Cleanup(unlock) }, nil},
	} {
		raised = nil
		is.so()
		for range 2 {
			h.once()
			if tip, alert := trayStatus.wantedLocked(); !alert || tip != "Spareshelf — "+is.says {
				t.Errorf("%s: the tray says %v, %q", is.what, alert, tip)
			}
			s.step(time.Now())
			if !s.status.Holding || s.status.Reason != is.says {
				t.Errorf("%s: the schedule says %+v", is.what, s.status)
			}
		}
		if len(raised) != 1 || raised[0] != capital(is.says)+". Home says what to do" {
			t.Errorf("%s: that was to be news once: %q", is.what, raised)
		}
		if is.over == nil {
			break
		}
		// Back again, it is as it was, and the late folder is no news.
		is.over()
		h.once()
		if tip, _ := trayStatus.wantedLocked(); len(raised) != 1 || h.notified[settingsID] || !strings.Contains(tip, "Letters") && !strings.Contains(tip, "1 folder") {
			t.Errorf("%s: then %q, and the tray says %q", is.what, raised, tip)
		}
	}
}

// Somebody who has their PC on for an hour at a time hears of a late backup as well, once it
// has been known to be late for long enough altogether.
func TestLatenessAddsUpWhileThePCIsOn(t *testing.T) {
	var raised []string
	old := raise
	raise = func(_, body string) { raised = append(raised, body) }
	defer func() { raise = old }()

	a, _ := freshPC(t, "Letters")
	nobodyLooks()
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, state := configIDFor(t, a, "Letters"), filepath.Join(t.TempDir(), "heartbeat.json")
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "6h"; return nil }); err != nil {
		t.Fatal(err)
	}
	backedUp := func(ago time.Duration) {
		recordRun(history.Run{Started: time.Now().Add(-ago), Action: history.ActionBackup, SourceID: letters, Repo: "Here", Outcome: history.OutcomeSuccess})
	}
	on := func(ago time.Duration) (health.Result, map[string]time.Duration) {
		t.Helper()
		res, _, h := switchedOn(t, a, state, ago)
		return res, h.waited
	}

	backedUp(60 * 24 * time.Hour)
	for hour := 1; hour <= 2; hour++ {
		if res, waited := on(time.Hour + time.Minute); res != health.Wait || waited[letters+":stale"] < time.Duration(hour)*time.Hour {
			t.Errorf("after %d hours in all: %s, %v", hour, resultName(res), waited)
		}
	}
	if raised != nil {
		t.Errorf("before that it was news: %q", raised)
	}
	for range 2 {
		if res, _ := on(time.Minute); res != health.Fail {
			t.Errorf("after two hours in all it is %s", resultName(res))
		}
	}
	if len(raised) != 1 || raised[0] != "Letters has not been backed up for 60 days" {
		t.Errorf("it was to be news once: %q", raised)
	}

	// It counts from the start again once it was caught up.
	backedUp(5 * time.Hour)
	if res, waited := on(time.Hour); res != health.Success || len(waited) != 0 {
		t.Errorf("backed up again: %s, %v", resultName(res), waited)
	}
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "15m"; return nil }); err != nil {
		t.Fatal(err)
	}
	if res, waited := on(time.Hour); res != health.Wait || waited[letters+":stale"] >= warmUp {
		t.Errorf("late again: %s, %v", resultName(res), waited)
	}
}

func TestAlertIconIsADifferentValidPNG(t *testing.T) {
	icon := alertIcon()
	if bytes.Equal(icon, trayIcon) || !bytes.HasPrefix(icon, []byte("\x89PNG")) {
		t.Fatal("the alert icon was not drawn")
	}
}

func TestTrayTooltipFitsWindows(t *testing.T) {
	long := strings.Repeat("x", 300)
	if n := len([]rune(trayTooltip(true, true, false, long))); n > 127 {
		t.Fatalf("tooltip is %d characters; Windows cuts at 127", n)
	}
	if got := trayTooltip(false, true, true, ""); got != "Spareshelf — backups healthy" {
		t.Fatalf("healthy tooltip = %q", got)
	}
	if got := trayTooltip(true, true, true, "Alpha is being backed up, and has no complete backup yet"); got !=
		"Spareshelf — Alpha is being backed up, and has no complete backup yet (schedule paused)" {
		t.Fatalf("with something worth a word it is %q", got)
	}
}
