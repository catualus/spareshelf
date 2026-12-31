package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
)

// Activity answers "every failure of this source", a page at a time, and
// files restores and upkeep under what they were of.
func TestActivityFiltersAndPages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	cfg := config.Default("restic")
	cfg.Sources = []config.Source{{ID: "docs", Name: "Documents", Kind: config.KindFolder, Category: "documents",
		Paths: []string{home}, Repo: "personal", Enabled: true}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	logf, err := history.Default()
	if err != nil || !strings.HasPrefix(logf.Path, home) {
		t.Fatalf("history is not the throwaway one: %v", err)
	}

	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.Local)
	add := func(r history.Run) {
		at = at.Add(time.Hour)
		r.Started = at
		if err := logf.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	backup := func(outcome history.Outcome) history.Run {
		return history.Run{Action: history.ActionBackup, SourceID: "docs", SourceName: "Docs (old name)", Outcome: outcome}
	}
	for i := 0; i < 5; i++ {
		add(backup(history.OutcomeFailed))
		add(backup(history.OutcomeSuccess))
	}
	add(history.Run{Action: history.ActionBackup, SourceID: "gone", SourceName: "Old photos", Outcome: history.OutcomePartial})
	add(history.Run{Action: history.ActionRestore, SourceID: "personal/source:docs", SourceName: "letter.docx",
		Outcome: history.OutcomeSuccess, Warnings: []string{"letter.docx was left as it is"}})
	add(history.Run{Action: history.ActionRestore, SourceID: "snapshot:abc", SourceName: "C:\\Users", Outcome: history.OutcomeSuccess})
	add(history.Run{Action: history.ActionCheck, SourceID: "repo:personal", SourceName: "personal", Repo: "personal",
		Outcome: history.OutcomeFailed})
	stopped := backup(history.OutcomeCancelled)
	stopped.Interrupted = true
	add(stopped)

	a := &App{}
	all := a.Activity(ActivityQuery{})
	if all.Error != "" || all.Total != 15 || len(all.Runs) != 15 {
		t.Fatalf("everything: %d of %d, %q", len(all.Runs), all.Total, all.Error)
	}
	var names []string
	for _, s := range all.Sources {
		names = append(names, s.ID+"="+s.Name)
	}
	if got := strings.Join(names, ", "); got != "docs=Documents, gone=Old photos, repo:personal=personal" {
		t.Errorf("sources: %s", got)
	}

	q := ActivityQuery{Source: "docs", Outcome: "problems"}
	if v := a.Activity(q); v.Total != 5 {
		t.Errorf("failures of docs: %d, want 5", v.Total)
	}
	// The interrupted run is not a problem, but it is stopped.
	if v := a.Activity(ActivityQuery{Source: "docs", Outcome: "stopped"}); v.Total != 1 || !v.Runs[0].Interrupted {
		t.Errorf("stopped runs of docs: %+v", v)
	}
	// A restore from Files counts as the source's; a whole-snapshot one does not.
	if v := a.Activity(ActivityQuery{Source: "docs", Action: "restore"}); v.Total != 1 || len(v.Runs[0].Warnings) != 1 {
		t.Errorf("restores of docs: %+v", v)
	}
	if v := a.Activity(ActivityQuery{Source: "repo:personal"}); v.Total != 1 || v.Runs[0].Action != history.ActionCheck {
		t.Errorf("upkeep of personal: %+v", v)
	}

	// Pages, newest first, and the last one short.
	first := a.Activity(ActivityQuery{Source: "docs", Action: "backup", Limit: 4})
	last := a.Activity(ActivityQuery{Source: "docs", Action: "backup", Limit: 4, Offset: 8})
	if first.Total != 11 || len(first.Runs) != 4 || len(last.Runs) != 3 {
		t.Fatalf("pages: first %d, last %d, of %d", len(first.Runs), len(last.Runs), first.Total)
	}
	if !first.Runs[0].Started.After(last.Runs[0].Started) {
		t.Error("pages are not newest first")
	}
	if v := a.Activity(ActivityQuery{Offset: 1000}); len(v.Runs) != 0 || v.Total != 15 {
		t.Errorf("past the end: %d runs of %d", len(v.Runs), v.Total)
	}
}
