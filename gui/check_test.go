package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/secrets"
)

// What a check says decides whether someone thinks their backups are lost. A
// server that was off when it ran "failed its integrity check", and so did
// storage whose check someone had cancelled.
func TestWhatACheckSays(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	folder := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", folder)
	backUp(t, a, "Letters")

	check := func(when, want string) {
		t.Helper()
		if msg := a.StartCheck("Drive"); msg != "" {
			t.Fatalf("%s: %s", when, msg)
		}
		idle(t, runner)
		if s := runner.snapshot(); !strings.HasPrefix(s.Message, want) {
			t.Errorf("%s: %q", when, s.Message)
		}
	}
	check("sound storage", "Drive checked — no damage found")

	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	drive := settings(t, a).Repos[0]
	away := drive
	away.URL, away.Backend, away.Account, away.Drive = "sftp://ann@127.0.0.1:1/spareshelf", "sftp", "ann", nil
	if err := store.Set(away.AccountSecret(), "secret"); err != nil {
		t.Fatal(err)
	}
	use := func(r config.Repo) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { c.Repos[0] = r; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	use(away)
	check("a server that is off", "Drive could not be checked. The s")
	use(drive)

	// One file less in the storage, as a drive that is going bad would have it.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	err = filepath.WalkDir(filepath.Join(folder, "data"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Remove(p)
	})
	if err != nil {
		t.Fatal(err)
	}
	check("storage with a file missing", "Drive failed its integrity check. Some of what is stored there is damaged")
	if !strings.Contains(logged.String(), "check: Drive: pack ") {
		t.Errorf("the log does not say what is damaged:\n%s", logged.String())
	}
}

// With the connection gone, restic misses everything it had not looked at yet. The
// storage was said to be damaged, and all of that counted as unreadable.
func TestACheckThatIsCutOff(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	t.Setenv(resticSays, `{"message_type":"error","error":{"message":"List(data) failed: ssh command exited: exit status 255"}}
{"message_type":"error","error":{"message":"pack df5eca05c6dd: does not exist"}}
{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}`)
	if msg := startRepoJob("check", "Drive", history.ActionCheck, func() repoJob {
		job := a.checkJob("Drive")
		if job.repo != nil {
			job.repo.Binary = self
		}
		return job
	}, a.runCheck); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !strings.HasPrefix(s.Message, "Drive could not be checked. The connection to the storage broke off.") {
		t.Errorf("%q", s.Message)
	}
	if run := lastRun(t); run.Action != history.ActionCheck || run.Outcome != history.OutcomeFailed || run.Damaged || run.ErrorCount != 0 {
		t.Errorf("in the history: %+v", run)
	}
}

// Every check read the same eighth of the data, so what had changed in any other
// was found when somebody wanted it back, and not before.
func TestEveryPartIsReadInTurn(t *testing.T) {
	a, home := freshPC(t, "Letters")
	folder := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", folder)
	putNoise(t, filepath.Join(home, "Letters"), "scan.jpg", 1<<20)
	backUp(t, a, "Letters")

	// One byte of the picture is another one now, and the file as long as before.
	damaged := false
	if err := filepath.WalkDir(filepath.Join(folder, "data"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil || len(data) < 1<<19 {
			return err
		}
		data[1000] ^= 1
		damaged = true
		return errors.Join(os.Chmod(p, 0o600), os.WriteFile(p, data, 0o600))
	}); err != nil || !damaged {
		t.Fatalf("nothing was damaged: %v", err)
	}

	var read []int
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for range checkParts {
		if msg := a.StartCheck("Drive"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		run := lastRun(t)
		if slices.Contains(read, run.Part) {
			t.Fatalf("part %d is read again after %v", run.Part, read)
		}
		read = append(read, run.Part)
		if run.Outcome == history.OutcomeFailed {
			// And that part is not passed over because of it.
			if next, err := partToCheck("Drive"); err != nil || next != run.Part {
				t.Errorf("after part %d failed comes %d (%v)", run.Part, next, err)
			}
			return
		}
	}
	t.Errorf("the parts %v were read, and the damage was in none of them", read)
}

func TestWhosePartItIs(t *testing.T) {
	newProfile(t)
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-24 * time.Hour)
	for _, c := range []struct {
		run  history.Run
		want int
	}{
		{history.Run{Repo: "Drive", Outcome: history.OutcomeSuccess}, 2}, // as every one was before they took turns
		{history.Run{Repo: "Drive", Outcome: history.OutcomeSuccess, Part: 2}, 3},
		{history.Run{Repo: "NAS", Outcome: history.OutcomeSuccess, Part: 7}, 3},
		{history.Run{Repo: "Drive", Outcome: history.OutcomeCancelled, Part: 3}, 3},
		{history.Run{Repo: "Drive", Outcome: history.OutcomeFailed, Part: 3, Interrupted: true}, 3},
		{history.Run{Repo: "Drive", Outcome: history.OutcomeSuccess, Part: 3}, 4},
		{history.Run{Repo: "Drive", Outcome: history.OutcomeFailed}, 4}, // found out by an archive, say
		{history.Run{Repo: "Drive", Outcome: history.OutcomeSuccess, Part: 8}, 1},
	} {
		at = at.Add(time.Minute)
		c.run.Started, c.run.Action = at, history.ActionCheck
		if err := runs.Append(c.run); err != nil {
			t.Fatal(err)
		}
		if got, err := partToCheck("Drive"); err != nil || got != c.want {
			t.Errorf("after %+v comes part %d, want %d (%v)", c.run, got, c.want, err)
		}
	}
}

// A check reads an eighth of the data. That nothing is wrong with one says nothing of what was
// found in another, and storage counted as sound again after it. Then old backups were removed
// from there, which has the rest be written anew.
func TestDamageInAPartThatWasNotRead(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Settings.PruneEveryDays, c.Settings.CheckEveryDays, c.Settings.ThrottleWhileGaming = 30, 0, false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	damaged := func(name, pack string) restore.Lost {
		return restore.Lost{Path: "/C/Letters/" + name, Unsound: true,
			Why: "decrypting blob <data/a2a4863a> from pack " + pack + "b0c2b3853fa12e failed: ciphertext verification failed"}
	}
	noteUnsound("Drive", "Letters", []restore.Lost{damaged("a.txt", "02"), damaged("b.txt", "04"), damaged("c.txt", "02")})
	found := humanTime(lastRun(t).Started)

	for _, c := range []struct {
		part  int
		says  string
		sound bool // and nothing else is known to be wrong
	}{
		{3, "Nothing is wrong with the part of the data that it read, but the damage found on " + found +
			" is in another one. The next check reads that", false},
		{5, "", true},
	} {
		if next, err := partToCheck("Drive"); err != nil || next != c.part {
			t.Errorf("the next check reads part %d, want %d (%v)", next, c.part, err)
		}
		if msg := a.StartCheck("Drive"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		want := "Drive checked — no damage found"
		if !c.sound {
			want = "Drive was checked. " + c.says + "."
		}
		if end := runner.snapshot(); end.Message != want || end.Failed == c.sound {
			t.Errorf("the check of part %d ends with %q, failed: %v", c.part, end.Message, end.Failed)
		}
		if m := a.Maintenance()[0]; m.CheckOK != c.sound || m.CheckError != c.says {
			t.Errorf("after part %d Settings has %v and %q", c.part, m.CheckOK, m.CheckError)
		}
		if hurt := unsound(settings(t, a))["Drive"]; hurt == c.sound {
			t.Errorf("after part %d it counts as damaged: %v", c.part, hurt)
		}
		var st ScheduleStatus
		(&scheduler{app: a}).maintenanceStep(settings(t, a), time.Now().AddDate(0, 0, 40), &st)
		idle(t, runner)
		if pruned := lastRun(t).Action == history.ActionPrune; pruned != c.sound {
			t.Errorf("after part %d old backups are removed: %v", c.part, pruned)
		}

		// Whoever asks for it hears why not, and nothing is written down as having failed.
		why := "damage was found in it on " + found + ", and deleting anything could make that worse"
		if m := a.Maintenance()[0]; m.CanPrune != c.sound || (m.Blocker == why) == c.sound {
			t.Errorf("after part %d Settings has it as to be cleaned up: %v, %q", c.part, m.CanPrune, m.Blocker)
		}
		before := lastRun(t)
		msg := a.StartPrune("Drive")
		idle(t, runner)
		if !c.sound && (msg != "“Drive” was not cleaned up: "+why || !lastRun(t).Started.Equal(before.Started)) || c.sound && msg != "" {
			t.Errorf("after part %d, asked for by hand: %q, and then %+v", c.part, msg, lastRun(t))
		}
	}
}
