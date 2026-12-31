package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/invite"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

const testGiB = 1 << 30

// livesIn leaves in a folder what somebody's Spareshelf leaves there.
func livesIn(t *testing.T, folder string, bytes int64, backups int) {
	t.Helper()
	putFile(t, folder, "config", 155)
	putFile(t, folder, `keys\one`, 400)
	for i := range backups {
		putFile(t, folder, fmt.Sprintf(`snapshots\%d`, i), 100)
	}
	if err := os.Truncate(putFile(t, folder, `data\ab\pack`, 0), bytes); err != nil {
		t.Fatal(err)
	}
}

// saysOf is what is written down in a space.
func saysOf(t *testing.T, folder string) (says storage.Terms) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(folder, storage.TermsFile))
	if err == nil {
		err = json.Unmarshal(b, &says)
	}
	if err != nil {
		t.Fatal(err)
	}
	return says
}

func hasSecret(t *testing.T, name string) bool {
	t.Helper()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	return store.Has(name)
}

// All that somebody does with a space they gave away: they see what is in it, change its
// size, stop it, type its login again, invite once more, take it back, and give it to the
// next one.
func TestTheSpacesSomebodyGave(t *testing.T) {
	emptyDesk(t)
	var told []string
	was := raise
	raise = func(title, body string) { told = append(told, title+". "+body) }
	t.Cleanup(func() { raise = was })
	top := t.TempDir()
	folder := filepath.Join(top, "theirs", "spareshelf")
	if err := os.Mkdir(filepath.Join(top, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	newProfile(t)
	// It would read every file through for each list of them, and there are gigabytes.
	port := storagetest.Serve(t, "s3", "--auth-key", "THEIRS,their-secret", "--auth-key", "NEXT,next-secret", "--etag-hash=", top)
	var deleted atomic.Bool // whether Ann's key is, at the provider
	at := storagetest.InFront(t, port, func(r *http.Request, _, _ string) int {
		if deleted.Load() && strings.Contains(r.Header.Get("Authorization"), "Credential=THEIRS/") {
			return http.StatusForbidden
		}
		return 0
	})
	a, _ := freshPC(t)
	given(t, a, "Drive", filepath.Join(t.TempDir(), "own"))
	set := func(change func(*config.Config)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { change(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	set(func(c *config.Config) { c.Settings.ThrottleWhileGaming = false })
	g := Gift{Storage: "Drive", To: "Ann", From: "Cat", LimitBytes: testGiB, Login: storage.Draft{Kind: storage.KindS3,
		Endpoint: at, Bucket: "theirs", KeyID: "THEIRS", Secret: "their-secret"}}
	give := func() string {
		t.Helper()
		if got := a.TrySpace(t.Context(), g); !got.Passed {
			t.Fatalf("the login: %+v", got)
		}
		if got := a.GiveSpace(g); got.Error != "" || len(got.Wrong) != 0 {
			t.Fatalf("giving it: %+v", got)
		}
		v := a.Spaces()
		if v.Error != "" || len(v.Spaces) != 1 || !slices.Equal(v.CanGive, []string{"Drive"}) {
			t.Fatalf("the list: %+v", v)
		}
		return v.Spaces[0].ID
	}

	id := give()
	v := a.Spaces().Spaces[0]
	if v.To != "Ann" || v.Storage != "Drive" || v.LimitBytes != testGiB || v.State != "" || !v.Seen.IsZero() || v.NoLogin || v.Until.IsZero() ||
		v.Where != "theirs/spareshelf at "+at ||
		v.Login != (storage.Draft{Kind: storage.KindS3, Endpoint: at, Bucket: "theirs", Folder: "spareshelf", KeyID: "THEIRS", Passed: true}) {
		t.Errorf("before it was looked at: %+v", v)
	}
	if s := settings(t, a).Spaces[0]; s.ID == "" || s.ID != saysOf(t, folder).ID {
		t.Errorf("it is %q in the settings, and says %+v", s.ID, saysOf(t, folder))
	}
	look := func(want string) SpaceView {
		t.Helper()
		v := a.LookAtSpace(t.Context(), id)
		if v.Error != "" || v.State != want || v.Seen.IsZero() || v.Other || v.Use.Mark != "" {
			t.Fatalf("want it to be %q: %+v", want, v)
		}
		if again := a.Spaces().Spaces[0]; again.State != v.State || again.Used != v.Used || again.Over != v.Over || again.Note != v.Note {
			t.Errorf("remembered as %+v, and it was %+v", again, v)
		}
		return v
	}
	if v := look(spaceInvited); v.Used != 0 || v.Note != "" {
		t.Errorf("nobody is in it: %+v", v)
	}
	until := settings(t, a).Spaces[0].Until
	set(func(c *config.Config) { c.Spaces[0].Until = time.Now().Add(-time.Hour) })
	look(spaceExpired)
	set(func(c *config.Config) { c.Spaces[0].Until = until })

	// ---- Ann moves in, and stores more than she was given
	over := func() (n int) {
		for _, why := range homeSays(t, a) {
			if why != dueOver {
				t.Errorf("Home says of the space that it is %q", why)
			}
			n++
		}
		return n
	}
	livesIn(t, folder, testGiB*6/5, 3)
	if v := look(spaceUsed); v.Use.Backups != 3 || v.Used < testGiB*6/5 || v.Over != v.Used-testGiB || time.Since(v.Use.Newest) > time.Minute || over() != 1 {
		t.Errorf("with 1.2 GiB in it: %+v, and Home has %d", v, over())
	}
	resized := func(bytes int64) SpaceView {
		t.Helper()
		got := a.SetSpaceSize(id, bytes)
		if got.Error != "" || len(got.Wrong) != 0 {
			t.Fatalf("a size of %d: %+v", bytes, got)
		}
		if says := saysOf(t, folder); says.LimitBytes != bytes || says.ID != settings(t, a).Spaces[0].ID || settings(t, a).Spaces[0].LimitBytes != bytes || got.Space.Note != "" {
			t.Errorf("a size of %d: it says %+v, and %+v", bytes, says, got.Space)
		}
		return got.Space
	}
	if v := resized(2 * testGiB); v.Over != 0 || over() != 0 || v.LimitBytes != 2*testGiB || v.Used < testGiB*6/5 {
		t.Errorf("with more room: %+v", v)
	}
	if got := a.SetSpaceSize(id, 5); wrongIn(got.Wrong) != "limit" || saysOf(t, folder).LimitBytes != 2*testGiB || settings(t, a).Spaces[0].LimitBytes != 2*testGiB {
		t.Errorf("a size that is none: %+v", got)
	}
	// Made smaller than what is in it: that may stay, and is no reason to tell anybody.
	if v := resized(testGiB); v.Over != 0 || over() != 0 {
		t.Errorf("with less room than she uses: %+v", v)
	}

	// ---- what the space says of itself is not what it should
	note := filepath.Join(folder, storage.TermsFile)
	says := saysOf(t, folder)
	for what, c := range map[string]struct {
		do   func() error
		note string
	}{
		"another size": {func() error {
			more := says
			more.LimitBytes = storage.MaxSpace
			b, _ := json.Marshal(more)
			return os.WriteFile(note, b, 0o600)
		}, "other"},
		"nothing": {func() error { return os.Remove(note) }, "missing"},
	} {
		if err := c.do(); err != nil {
			t.Fatal(err)
		}
		if v := look(spaceUsed); v.Note != c.note {
			t.Errorf("it says %s: %+v", what, v)
		}
		if v := resized(testGiB); v.Over != 0 || saysOf(t, folder) != says {
			t.Errorf("it said %s, and now %+v: %+v", what, saysOf(t, folder), v)
		}
	}

	// ---- stopped, and going on
	if got := a.StopSpace(id, true); got.Error != "" || got.Space.State != spaceStopped || got.Space.StoppedAt.IsZero() || !saysOf(t, folder).Stopped {
		t.Errorf("stopped: %+v", got)
	}
	if v := resized(3 * testGiB); v.State != spaceStopped || !saysOf(t, folder).Stopped {
		t.Errorf("a size while it is stopped: %+v", v)
	}
	if got := a.StopSpace(id, false); got.Error != "" || got.Space.State != spaceUsed || saysOf(t, folder).Stopped {
		t.Errorf("going on: %+v", got)
	}

	// ---- the login
	if got := a.SetSpaceLogin(t.Context(), id, "", "not it"); wrongIn(got.Wrong) != "secret" {
		t.Errorf("a login that does not get in: %+v", got)
	}
	look(spaceUsed) // with the one from before
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("given-" + id); err != nil {
		t.Fatal(err)
	}
	if v := a.LookAtSpace(t.Context(), id); !v.NoLogin || v.Error != "" || v.Refused || v.Use.Backups != 3 {
		t.Errorf("without a login: %+v", v)
	}
	if got := a.StopSpace(id, true); !strings.Contains(inWrong(got.Wrong), "Type it again") || saysOf(t, folder).Stopped {
		t.Errorf("stopped without a login: %+v", got)
	}
	if got := a.TakeBackSpace(id, false); !strings.Contains(got, "Type it again") || !settings(t, a).Spaces[0].BackAt.IsZero() {
		t.Errorf("taken back without a login: %q", got)
	}
	if got := a.SetSpaceLogin(t.Context(), id, "", "their-secret"); wrongIn(got.Wrong) != "keyId" {
		t.Errorf("without the key's ID: %+v", got)
	}
	if got := a.SetSpaceLogin(t.Context(), id, " THEIRS ", "their-secret\r\n"); got.Error != "" || len(got.Wrong) != 0 || got.Space.NoLogin || got.Space.State != spaceUsed || got.Changed {
		t.Errorf("typed again: %+v", got)
	}
	if got := a.SetSpaceLogin(t.Context(), id, "THEIRS", "their-secret"); got.Error != "" || len(got.Wrong) != 0 || got.Changed {
		t.Errorf("the same one once more: %+v", got)
	}
	if err := keepLogin(settings(t, a).Spaces[0].URL, storage.Draft{Kind: storage.KindS3, Endpoint: g.Login.Endpoint, Bucket: "theirs", KeyID: "THEIRS", Secret: "old"}); err != nil {
		t.Fatal(err)
	}
	if v := a.LookAtSpace(t.Context(), id); !v.Refused || v.NoLogin || !strings.Contains(v.Error, "does not take this login any more") || v.Use.Backups != 3 {
		t.Errorf("with one that was changed at the storage: %+v", v)
	}
	if got := a.SetSpaceLogin(t.Context(), id, "", "their-secret"); got.Error != "" || len(got.Wrong) != 0 || got.Space.Refused || !got.Changed {
		t.Errorf("the new password, which she needs as well: %+v", got)
	}

	// ---- another invitation
	again := a.InviteAgain(id)
	if again.Error != "" || again.Code == "" || desk.letter == nil || !settings(t, a).Spaces[0].Until.Equal(again.Until) {
		t.Fatalf("inviting again: %+v", again)
	}
	if i, err := invite.Open(desk.letter.data, again.Code, time.Now()); err != nil || i.To != "Ann" || i.From != "Cat" || i.LimitBytes != 3*testGiB || i.Login.Secret != "their-secret" {
		t.Errorf("it opens as %+v, %v", i, err)
	}

	// ---- found out by itself, once a day
	tried := map[string]time.Time{}
	tomorrow := time.Now().Add(25 * time.Hour)
	a.lookAtDue(time.Now(), tried)
	if len(tried) != 0 {
		t.Error("it was looked at twice in a day")
	}
	livesIn(t, folder, 4*testGiB, 4)
	a.lookAtDue(tomorrow, tried)
	if want := "Ann has more in Drive than you gave them. 4.0 GiB of 3.0 GiB. Home in Spareshelf says what you can do."; !slices.Equal(told, []string{want}) || over() != 1 {
		t.Errorf("told %q, and Home has %d", told, over())
	}
	a.lookAtDue(tomorrow.Add(25*time.Hour), tried)
	if len(told) != 1 {
		t.Errorf("told once more: %q", told)
	}

	// ---- it ends
	turn := make(chan struct{})
	if msg := runner.enqueue("check", "Drive", "check:Drive", func(ctx context.Context) { <-turn; runner.finish(ctx, false, "") }); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceEnding || v.Error != "" {
		t.Errorf("while it waits for its turn: %+v", v)
	}
	if desk.letter != nil {
		t.Error("the invitation can still be saved")
	}
	// Until then nothing more goes in.
	if says := saysOf(t, folder); !says.Stopped || says.TakenBack {
		t.Errorf("while it waits, the space says %+v", says)
	}
	for what, got := range map[string]string{
		"taken back twice": a.TakeBackSpace(id, false), "a size": inWrong(a.SetSpaceSize(id, testGiB).Wrong) + a.SetSpaceSize(id, testGiB).Error,
		"off the list": a.ForgetSpace(id), "invited": a.InviteAgain(id).Error, "kept": a.KeepSpace(id).Error,
		"given to the next one": a.GiveSpace(g).Error,
	} {
		if got == "" {
			t.Errorf("%s while it waits to be taken back", what)
		}
	}
	if msg := a.CancelQueued("delete", "space:"+id); msg != "" {
		t.Fatal(msg)
	}
	if v := a.Spaces().Spaces[0]; v.State != spaceKeeping && v.State != spaceUsed {
		t.Errorf("right after it was called off: %+v", v)
	}
	waitUntil(t, "Ann to have it again", func() bool { return !keptNow(id) })
	if v := look(spaceUsed); !v.BackAt.IsZero() || v.Note != "" || saysOf(t, folder).Stopped || over() != 1 {
		t.Errorf("after it was called off: %+v", v)
	}
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	close(turn)
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || s.Message != "Ann's space is taken back. 7 files, 4.0 GiB, were deleted." {
		t.Errorf("it ended with %+v", s)
	}
	left, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if !saysOf(t, folder).TakenBack || slices.ContainsFunc(left, func(e os.DirEntry) bool { return !e.IsDir() && e.Name() != storage.TermsFile }) {
		t.Errorf("there is still %v", left)
	}
	if r := lastRun(t); r.Action != history.ActionDelete || r.SourceID != "space:"+id || r.SourceName != "Ann's space" || r.Repo != "Drive" ||
		r.Outcome != history.OutcomeSuccess || r.Files != 7 || r.BytesFreed < 4*testGiB {
		t.Errorf("in Activity: %+v", r)
	}
	if v := a.Spaces().Spaces[0]; v.State != spaceBack || v.Used != 0 || v.Over != 0 || v.Note != "" || over() != 0 {
		t.Errorf("after that: %+v", v)
	}
	if n := settings(t, a).Given("Drive"); len(n) != 0 {
		t.Errorf("she still has %+v", n)
	}
	if got := a.StopSpace(id, false); !strings.Contains(got.Error, "You have taken this space back") {
		t.Errorf("going on after that: %+v", got)
	}

	// ---- the next one gets it, and Ann does not get in any more
	g.To = "Bob"
	if got := a.TrySpace(t.Context(), g); wrongIn(got.Wrong) != "keyId" ||
		!strings.Contains(inWrong(got.Wrong), "Ann was given this key, and gets in with it until you delete it. Make another one for Bob. ") {
		t.Errorf("with the key that Ann has: %+v", got)
	}
	g.Login.KeyID, g.Login.Secret = "NEXT", "next-secret"
	if got := a.TrySpace(t.Context(), g); got.Passed || len(got.Findings) != 1 || !strings.Contains(got.Findings[0].What, "Ann's key opens this bucket too") {
		t.Errorf("with one of his own, while hers still works: %+v", got)
	}
	deleted.Store(true)
	if next := give(); next != id {
		t.Fatalf("the same place is called %s and %s", id, next)
	}
	if v := look(spaceInvited); v.To != "Bob" || !v.BackAt.IsZero() || v.Used != 0 {
		t.Errorf("for the next one: %+v", v)
	}
	third := g
	third.To = "Cy" // it was tested with another name
	if got := a.GiveSpace(third); wrongIn(got.Wrong) != "keyId" || got.Code != "" || settings(t, a).Spaces[0].To != "Bob" {
		t.Errorf("given to a third one as well: %+v", got)
	}
	third.Login.KeyID = "THIRD"
	if got := a.TrySpace(t.Context(), third); !strings.Contains(got.Error, "You gave this place to Bob. Take it back first, or use another one for Cy. "+
		"If Cy is the same person, type Bob as the name, or take Bob's space off the list") {
		t.Errorf("the same place for a third one: %+v", got)
	}
	if msg := a.ForgetSpace(id); msg != "" || len(a.Spaces().Spaces) != 0 || hasSecret(t, "given-"+id) || len(seenSpaces(nil)) != 0 {
		t.Errorf("off the list: %q, %+v", msg, a.Spaces())
	}
	if saysOf(t, folder).TakenBack {
		t.Error("taking it off the list took it back")
	}
	if v := a.LookAtSpace(t.Context(), id); v.Error == "" || v.ID != "" {
		t.Errorf("a look at one that is off the list: %+v", v)
	}
	if give(); !hasSecret(t, "given-"+id) {
		t.Error("its login is not kept")
	}
	if msg := a.RemoveStorage("Drive"); msg != "" || hasSecret(t, "given-"+id) {
		t.Errorf("without the storage: %q, and the login is kept: %v", msg, hasSecret(t, "given-"+id))
	}
}

// homeSays is what Home has to say of each space that needs somebody.
func homeSays(t *testing.T, a *App) (why []string) {
	t.Helper()
	var home DashboardView
	home.fromHere(settings(t, a))
	for _, s := range home.Spaces {
		if s.To == "" || s.Storage != "Drive" || s.ID == "" {
			t.Errorf("Home has %+v", s)
		}
		why = append(why, s.Why)
	}
	return why
}

// inWrong is what is said under the fields that are wrong.
func inWrong(wrong map[string]string) string {
	var all []string
	for _, msg := range wrong {
		all = append(all, msg)
	}
	return strings.Join(all, " ")
}

// A folder on a NAS is opened by Windows, with the rights of whoever has the storage. And
// taking a space back can be cut off by the power.
func TestTakingBackAFolder(t *testing.T) {
	a, _ := freshPC(t)
	top := t.TempDir()
	given(t, a, "Drive", filepath.Join(top, "own"))
	folder := filepath.Join(top, "ann")
	terms := storage.Terms{Version: 1, ID: "ann's", Owner: "Cat", LimitBytes: testGiB}
	b, _ := json.Marshal(terms)
	if err := os.WriteFile(putFile(t, folder, storage.TermsFile, 0), b, 0o600); err != nil {
		t.Fatal(err)
	}
	livesIn(t, folder, 1000, 1)
	space := func(url string) config.Space {
		return config.Space{ID: terms.ID, To: "Ann", From: "Cat", Repo: "Drive", URL: url, LimitBytes: testGiB, GivenAt: time.Now()}
	}
	own, _ := settings(t, a).Repo("Drive")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Give(space(folder))
		c.Give(space(own.Folder()))
		c.Give(space(filepath.Dir(own.Folder())))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list := a.Spaces().Spaces
	if v := list[0]; v.Login != (storage.Draft{Kind: storage.KindNAS, Path: folder}) || v.NoLogin || v.Where != folder {
		t.Errorf("a folder: %+v", v)
	}
	for _, v := range list[1:] {
		if got := a.TakeBackSpace(v.ID, false); !strings.Contains(got, "“Drive” is in the same place") {
			t.Errorf("taking back %s: %q", v.Where, got)
		}
	}
	id := list[0].ID
	if got := a.SetSpaceLogin(t.Context(), id, "", "x"); !strings.Contains(got.Error, "Windows signs in") {
		t.Errorf("a login for it: %+v", got)
	}
	// Taking one back can take an hour. Until then it has to be left alone, and only that one.
	for i, want := range []string{errSpaceWork.Error(), ""} {
		work := workOn(list[i].ID)
		work.Lock()
		if got := a.SetSpaceSize(id, testGiB); got.Error != want || len(got.Wrong) != 0 {
			t.Errorf("a size while %s is being worked on: %+v", list[i].Where, got)
		}
		if i == 0 {
			for what, got := range map[string]string{"a login": a.SetSpaceLogin(t.Context(), id, "", "x").Error, "kept": a.KeepSpace(id).Error,
				"off the list": a.ForgetSpace(id), "invited": a.InviteAgain(id).Error, "taken back": a.TakeBackSpace(id, false)} {
				if got != want {
					t.Errorf("%s while something else is done to it: %q", what, got)
				}
			}
			if got := a.RemoveStorage("Drive"); !strings.Contains(got, "is being changed right now") {
				t.Errorf("without the storage while something is done to a space in it: %q", got)
			}
		}
		work.Unlock()
	}

	// The power went after it had begun.
	cutOff := func(deleting bool) SpaceView {
		t.Helper()
		if v := a.LookAtSpace(t.Context(), id); v.Seen.IsZero() || v.Use.Files != 4 {
			t.Fatalf("before that: %+v", v)
		}
		if err := a.updateCfg(func(c *config.Config) error {
			if c.Spaces[0].BackAt = time.Now(); deleting {
				c.Spaces[0].ClearedAt = time.Now()
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		terms.TakenBack = true
		b, _ := json.Marshal(terms)
		if err := os.WriteFile(filepath.Join(folder, storage.TermsFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		v := a.Spaces().Spaces[0]
		if v.State != spaceCut || v.Cleared != deleting || !slices.Equal(homeSays(t, a), []string{dueCut}) {
			t.Errorf("cut off: %+v, and Home says %q", v, homeSays(t, a))
		}
		return v
	}
	// Nothing was deleted by then, so Ann can still have it.
	if v := cutOff(false); v.Use.Files != 4 {
		t.Errorf("cut off before anything was deleted: %+v", v)
	}
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceCut || v.Use.Files != 4 {
		t.Errorf("and looked at: %+v", v)
	}
	if got := a.KeepSpace(id); got.Error != "" || got.Space.State != spaceUsed || got.Space.Note != "" || saysOf(t, folder).TakenBack || saysOf(t, folder).Stopped {
		t.Errorf("Ann keeps it after all: %+v, and it says %+v", got, saysOf(t, folder))
	}
	if why := homeSays(t, a); len(why) != 0 {
		t.Errorf("and Home still says %q", why)
	}
	// And here something was. How far that came is not known before another look, and what was
	// found before it is no sign that all of it is still there.
	if v := cutOff(true); !v.Seen.IsZero() || v.Use.MovedIn || v.Used != 0 {
		t.Errorf("cut off while it was being deleted, and not looked at since: %+v", v)
	}
	// Whichever file it was that is gone: that nothing is left of the backups does not depend on it.
	for _, gone := range []string{`data\ab\pack`, "config"} {
		if err := os.Remove(filepath.Join(folder, gone)); err != nil {
			t.Fatal(err)
		}
		if got := a.KeepSpace(id); !strings.Contains(got.Error, "Part of it is deleted already") || !saysOf(t, folder).TakenBack || a.Spaces().Spaces[0].State != spaceCut {
			t.Errorf("Ann keeps it without %s: %+v", gone, got)
		}
	}
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if v := a.Spaces().Spaces[0]; v.State != spaceBack || !saysOf(t, folder).TakenBack || len(homeSays(t, a)) != 0 {
		t.Errorf("taken back after that: %+v, %+v", v, runner.snapshot())
	}

	// That is the end of it, on another PC with these settings too, which knows nothing of what
	// was found. What comes to be there later is somebody else's.
	seenSpaces(func(all map[string]seenSpace) { clear(all) })
	photo := putFile(t, folder, `photos\one.jpg`, 10)
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceBack || v.Error != "" || !v.Seen.IsZero() || len(homeSays(t, a)) != 0 {
		t.Errorf("with something else in its place: %+v", v)
	}
	if msg := a.TakeBackSpace(id, false); !strings.Contains(msg, "taken back already") {
		t.Errorf("taken back once more: %q", msg)
	}
	if got := a.KeepSpace(id); !strings.Contains(got.Error, "Nothing is left") {
		t.Errorf("Ann keeps what she has no more: %+v", got)
	}
	if idle(t, runner); !slices.Contains(filesThere(t, folder), "photos/one.jpg") {
		t.Errorf("%s is gone", photo)
	}
}

// filesThere is every file in a folder, by its path from there.
func filesThere(t *testing.T, folder string) (all []string) {
	t.Helper()
	err := filepath.WalkDir(folder, func(at string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(folder, at)
			all = append(all, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

var annsTerms = storage.Terms{Version: 1, ID: "ann's", Owner: "Cat", LimitBytes: testGiB}

// moveIn has somebody move into a folder, with backups that nobody else's are like. says is
// what is written down there, and may be nil.
func moveIn(t *testing.T, folder, who string, says *storage.Terms) {
	t.Helper()
	livesIn(t, folder, 1000, 3)
	if err := os.WriteFile(filepath.Join(folder, "config"), []byte(strings.Repeat(who, 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if says != nil {
		b, _ := json.Marshal(says)
		if err := os.WriteFile(filepath.Join(folder, storage.TermsFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// annsFolder is a PC whose owner gave Ann a folder on a NAS. She has moved in, and it was
// looked at. Nobody is told anything by any test that uses it.
func annsFolder(t *testing.T) (a *App, folder, id string) {
	t.Helper()
	was := raise
	raise = func(title, _ string) { t.Errorf("it told its owner: %s", title) }
	t.Cleanup(func() { raise = was })
	a, _ = freshPC(t)
	given(t, a, "Drive", filepath.Join(t.TempDir(), "own"))
	folder = filepath.Join(t.TempDir(), "ann")
	moveIn(t, folder, "Ann", &annsTerms)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Settings.ThrottleWhileGaming = false
		c.Give(config.Space{ID: annsTerms.ID, To: "Ann", From: "Cat", Repo: "Drive", URL: folder, LimitBytes: testGiB, GivenAt: time.Now()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id = a.Spaces().Spaces[0].ID
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceUsed || v.Other || v.Error != "" || len(homeSays(t, a)) != 0 {
		t.Fatalf("Ann's: %+v", v)
	}
	return a, folder, id
}

// holdUp has everything else wait until next is called.
func holdUp(t *testing.T) (next func()) {
	t.Helper()
	turn := make(chan struct{})
	if msg := runner.enqueue("check", "Drive", "check:Drive", func(ctx context.Context) { <-turn; runner.finish(ctx, false, "") }); msg != "" {
		t.Fatal(msg)
	}
	next = sync.OnceFunc(func() { close(turn) })
	t.Cleanup(next)
	return next
}

// A folder can be given to somebody else, by hand or from another PC, and a login be made
// again. However often Spareshelf looks at that, it is not what Ann was given, and is left alone.
func TestSomethingElseInThePlaceOfASpace(t *testing.T) {
	bobs := storage.Terms{Version: 1, ID: "bob's", Owner: "Cat", LimitBytes: 2 * testGiB}
	for what, put := range map[string]func(folder string){
		"Bob's space":              func(folder string) { moveIn(t, folder, "Bob", &bobs) },
		"backups that say nothing": func(folder string) { moveIn(t, folder, "Cat's other PC", nil) },
		"pictures":                 func(folder string) { putFile(t, folder, `photos\one.jpg`, 10) },
	} {
		t.Run(what, func(t *testing.T) {
			a, folder, id := annsFolder(t)
			change := func() []string {
				t.Helper()
				if err := os.RemoveAll(folder); err != nil {
					t.Fatal(err)
				}
				put(folder)
				return filesThere(t, folder)
			}
			there := change()
			tried := map[string]time.Time{}
			for day := range 3 {
				a.lookAtDue(time.Now().Add(time.Duration(day+1)*25*time.Hour), tried)
				if v := a.Spaces().Spaces[0]; !v.Other || v.Over != 0 || !slices.Equal(homeSays(t, a), []string{dueOther}) {
					t.Errorf("on day %d: %+v, and Home says %q", day+1, v, homeSays(t, a))
				}
			}
			for what, got := range map[string]string{"a size": a.SetSpaceSize(id, testGiB).Error, "stopped": a.StopSpace(id, true).Error,
				"invited": a.InviteAgain(id).Error, "taken back": a.TakeBackSpace(id, false)} {
				if got != storage.ErrOther.Error() {
					t.Errorf("%s: %q", what, got)
				}
			}
			if s := settings(t, a).Spaces[0]; !s.BackAt.IsZero() || !s.StoppedAt.IsZero() || runner.busy() {
				t.Errorf("and it was written down: %+v", s)
			}

			// While it waits for its turn, which can be hours.
			if err := os.RemoveAll(folder); err != nil {
				t.Fatal(err)
			}
			moveIn(t, folder, "Ann", &annsTerms)
			next := holdUp(t)
			if msg := a.TakeBackSpace(id, false); msg != "" {
				t.Fatal(msg)
			}
			change()
			next()
			idle(t, runner)
			if s := runner.snapshot(); !s.Failed || s.Message != storage.ErrOther.Error()+" Nothing was deleted." {
				t.Errorf("it ended with %+v", s)
			}
			if v := a.Spaces().Spaces[0]; !v.Other || !slices.Equal(homeSays(t, a), []string{dueOther}) {
				t.Errorf("and then: %+v, and Home says %q", v, homeSays(t, a))
			}
			if got := a.KeepSpace(id); got.Error != storage.ErrOther.Error() {
				t.Errorf("Ann keeps what is not hers: %+v", got)
			}
			if now := filesThere(t, folder); !slices.Equal(now, there) {
				t.Errorf("there was %q, and now %q", there, now)
			}
		})
	}
}

// Between deciding that and doing it there can be hours. Until something is deleted, all of it
// can be called off, and what was not there when somebody decided is not deleted.
func TestTakingBackIsCalledOff(t *testing.T) {
	a, folder, id := annsFolder(t)
	there := filesThere(t, folder)
	asBefore := func(what, state string) {
		t.Helper()
		if s := settings(t, a).Spaces[0]; !s.BackAt.IsZero() || !s.ClearedAt.IsZero() {
			t.Errorf("%s, the settings have %+v", what, s)
		}
		if v := a.LookAtSpace(t.Context(), id); v.State != state || v.Note != "" || saysOf(t, folder) != annsTerms || len(homeSays(t, a)) != 0 {
			t.Errorf("%s: %+v, and it says %+v", what, v, saysOf(t, folder))
		}
		if now := filesThere(t, folder); !slices.Equal(now, there) {
			t.Errorf("%s there is %q, and there was %q", what, now, there)
		}
	}
	// begun takes it back and stops it before it comes to anything.
	begun := func() {
		t.Helper()
		next, work := holdUp(t), workOn(id)
		if msg := a.TakeBackSpace(id, false); msg != "" {
			t.Fatal(msg)
		}
		work.Lock()
		next()
		waitUntil(t, "it to begin", func() bool { return runner.snapshot().Kind == "delete" && runner.running() })
		if msg := a.CancelJob("space:" + id); msg != "" {
			t.Error(msg)
		}
		work.Unlock()
		idle(t, runner)
	}
	begun()
	if s := runner.snapshot(); s.Failed || s.Message != "Cancelled. Nothing was deleted, and Ann keeps the space." {
		t.Errorf("it ended with %+v", s)
	}
	if r := lastRun(t); r.Outcome != history.OutcomeCancelled || r.Files != 0 {
		t.Errorf("in Activity: %+v", r)
	}
	asBefore("stopped right after it had begun", spaceUsed)

	// It was cut off before, and is tried once more. Then it is still to be taken back.
	if err := a.updateCfg(func(c *config.Config) error { c.Spaces[0].BackAt = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	begun()
	if s := runner.snapshot(); s.Failed || s.Message != "Cancelled. Nothing was deleted." || a.Spaces().Spaces[0].State != spaceCut {
		t.Errorf("stopped the second time, it ended with %+v", s)
	}
	next := holdUp(t)
	if msg := a.TakeBackSpace(id, false) + a.CancelQueued("delete", "space:"+id); msg != "" {
		t.Fatal(msg)
	}
	next()
	idle(t, runner)
	if v := a.Spaces().Spaces[0]; v.State != spaceCut || v.Cleared || keptNow(id) {
		t.Errorf("out of the queue the second time: %+v", v)
	}
	if got := a.KeepSpace(id); got.Error != "" || got.Space.State != spaceUsed {
		t.Errorf("Ann keeps it: %+v", got)
	}
	asBefore("kept", spaceUsed)

	// Spareshelf quits while it waits. There is no time to put anything right then.
	next = holdUp(t)
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	next()
	quit := runner
	quit.shutdown(5 * time.Second)
	newRunner(t)
	if v := a.Spaces().Spaces[0]; v.State != spaceCut || v.Cleared || !slices.Equal(homeSays(t, a), []string{dueCut}) {
		t.Errorf("after Spareshelf was quit: %+v", v)
	}
	if got := a.KeepSpace(id); got.Error != "" {
		t.Errorf("Ann keeps it: %+v", got)
	}
	asBefore("kept after that", spaceUsed)

	// Nobody was in it when it was to be taken back, and somebody is by then.
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(annsTerms)
	if err := os.WriteFile(putFile(t, folder, storage.TermsFile, 0), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceInvited {
		t.Fatalf("without anybody in it: %+v", v)
	}
	next = holdUp(t)
	if msg := a.TakeBackSpace(id, true); msg != "" {
		t.Fatal(msg)
	}
	moveIn(t, folder, "Ann", nil)
	next()
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || s.Message != "There is something in Ann's space now, and there was nothing when you decided to take it back. "+
		"Nothing was deleted, and Ann keeps the space." {
		t.Errorf("it ended with %+v", s)
	}
	asBefore("with somebody in it by then", spaceUsed)

	// And in the end it is taken back, by whoever knows what is in it.
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if v := a.Spaces().Spaces[0]; v.State != spaceBack || !slices.Equal(filesThere(t, folder), []string{storage.TermsFile}) {
		t.Errorf("taken back: %+v, and there is %q", v, filesThere(t, folder))
	}
}

// Some program has a file open, and everything else goes. What is left is no longer anything
// that Ann could keep, though it is the very file that says that she has moved in.
func TestAFileThatWillNotGo(t *testing.T) {
	a, folder, id := annsFolder(t)
	let := heldOpen(t, filepath.Join(folder, "config"), syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE)
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "had been deleted by then. Take it back again to delete the rest.") {
		t.Errorf("it ended with %+v", s)
	}
	let()
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceCut || !v.Cleared || !v.Use.MovedIn || v.Other {
		t.Errorf("with that file left: %+v", v)
	}
	if got := a.KeepSpace(id); got.Error != errPartGone.Error() || !saysOf(t, folder).TakenBack {
		t.Errorf("Ann keeps it: %+v", got)
	}
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if v := a.Spaces().Spaces[0]; v.State != spaceBack || !slices.Equal(filesThere(t, folder), []string{storage.TermsFile}) {
		t.Errorf("and once more: %+v, %+v", v, runner.snapshot())
	}
}

// Another PC with the same settings has taken the space back. That is not undone by accident.
func TestTakenBackFromAnotherPC(t *testing.T) {
	a, folder, id := annsFolder(t)
	back := annsTerms
	back.TakenBack = true
	b, _ := json.Marshal(back)
	if err := os.WriteFile(filepath.Join(folder, storage.TermsFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceCut || !v.Elsewhere || v.Note != "" || !slices.Equal(homeSays(t, a), []string{dueCut}) {
		t.Errorf("with something left in it: %+v", v)
	}
	for what, got := range map[string]string{"a size": a.SetSpaceSize(id, 2*testGiB).Error, "going on": a.StopSpace(id, false).Error, "invited": a.InviteAgain(id).Error} {
		if !strings.Contains(got, "was taken back already") || !saysOf(t, folder).TakenBack {
			t.Errorf("%s: %q, and it says %+v", what, got, saysOf(t, folder))
		}
	}
	if msg := a.TakeBackSpace(id, false); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if v := a.Spaces().Spaces[0]; v.State != spaceBack || v.Elsewhere || !slices.Equal(filesThere(t, folder), []string{storage.TermsFile}) {
		t.Errorf("taken back from here too: %+v, %+v", v, runner.snapshot())
	}

	// There it got to the end.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Spaces[0].BackAt, c.Spaces[0].ClearedAt, c.Spaces[0].EmptyAt = time.Time{}, time.Time{}, time.Time{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if v := a.LookAtSpace(t.Context(), id); v.State != spaceBack || !v.Elsewhere || len(homeSays(t, a)) != 0 {
		t.Errorf("with nothing left in it: %+v", v)
	}
	if s := settings(t, a).Spaces[0]; !s.EmptyAt.IsZero() {
		t.Error("what Ann can write there was taken for what its owner did")
	}
	if msg := a.ForgetSpace(id); msg != "" || len(a.Spaces().Spaces) != 0 {
		t.Errorf("off the list: %q", msg)
	}
}

// What Home says of a space, and of those things the first that is so.
func TestWhatHomeSaysOfASpace(t *testing.T) {
	a, _, id := annsFolder(t)
	s := settings(t, a).Spaces[0]
	now := time.Now()
	long := now.Add(-8 * 24 * time.Hour)
	fine := storage.Use{Files: 3, Held: 1000, MovedIn: true, Theirs: true, Says: &annsTerms}
	with := func(change func(*storage.Use)) storage.Use { u := fine; change(&u); return u }
	for _, c := range []struct {
		what   string
		use    storage.Use
		at     time.Time
		failed bool
		space  func(*config.Space)
		want   string
	}{
		{"as it should be", fine, now, false, nil, ""},
		{"never looked at, and new", storage.Use{}, time.Time{}, true, nil, ""},
		{"never looked at, and not new", storage.Use{}, time.Time{}, true, func(s *config.Space) { s.GivenAt = long }, dueUnseen},
		{"tried in vain for a day", fine, now.Add(-24 * time.Hour), true, nil, ""},
		{"tried in vain for a week", fine, long, true, nil, dueUnseen},
		{"after a week away", fine, long, false, nil, ""},
		{"too much, a week ago", with(func(u *storage.Use) { u.Held = 2 * testGiB }), long, true, nil, dueOver},
		{"too much beside it", with(func(u *storage.Use) { u.Beside = 2 * testGiB }), now, false, nil, dueOver},
		{"not all of it counted", with(func(u *storage.Use) { u.Part = true }), now, false, nil, duePart},
		{"not all, and a week ago", with(func(u *storage.Use) { u.Part = true }), long, true, nil, dueUnseen},
		{"the folder is gone", storage.Use{Gone: true, Theirs: true}, now, false, nil, dueGone},
		{"something else is there", with(func(u *storage.Use) { u.Theirs = false; u.Held = 2 * testGiB }), now, false, nil, dueOther},
		{"cut off", fine, now, false, func(s *config.Space) { s.BackAt = now.Add(-time.Hour) }, dueCut},
		{"cut off, and something else is there", with(func(u *storage.Use) { u.Theirs = false }), now, false,
			func(s *config.Space) { s.BackAt = now.Add(-time.Hour) }, dueOther},
		{"taken back", fine, now, true, func(s *config.Space) { s.BackAt, s.EmptyAt = long, long }, ""},
	} {
		at := s
		if c.space != nil {
			c.space(&at)
		}
		seenSpaces(func(all map[string]seenSpace) { all[id] = seenSpace{At: c.at, Use: c.use} })
		if spaceTries.Delete(id); c.failed {
			spaceTries.Store(id, true)
		}
		got := spacesDue(&config.Config{Spaces: []config.Space{at}}, now)
		if len(got) > 1 || (len(got) == 1) != (c.want != "") || len(got) == 1 && got[0].Why != c.want {
			t.Errorf("%s: %+v, want %q", c.what, got, c.want)
		}
	}
	spaceTries.Delete(id)
}

// The owner's own key, typed where somebody else's is asked for: it opens that space too, and
// the next invitation would have it in it. So would one that opens the space of a second one.
func TestTheOwnersKeyIsNobodyElsesLogin(t *testing.T) {
	emptyDesk(t)
	top := t.TempDir()
	for _, bucket := range []string{"mine", "theirs", "bobs", "more"} {
		if err := os.Mkdir(filepath.Join(top, bucket), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	newProfile(t) // before the PC, so that both servers are there until that has stopped reading them, which else takes 6 minutes
	port := storagetest.Serve(t, "s3", "--auth-key", "OWN,own-secret", "--auth-key", "OTHER,other-secret", "--auth-key", "THEIRS,their-secret",
		"--auth-key", "BOBS,bobs-secret", "--auth-key", "BOTH,both-secret", top)
	only := map[string][]string{"THEIRS": {"theirs"}, "BOBS": {"bobs"}, "BOTH": {"theirs", "bobs"}} // and the rest open everything
	at := storagetest.InFront(t, port, func(r *http.Request, bucket, _ string) int {
		_, key, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		key, _, _ = strings.Cut(key, "/")
		if its, ok := only[key]; ok && !slices.Contains(its, bucket) {
			return http.StatusForbidden // which a key for one bucket is told everywhere else
		}
		return 0
	})
	a, _ := freshPC(t)
	if got := a.AddStorage(storage.Draft{Kind: storage.KindS3, Endpoint: at, Bucket: "mine", KeyID: "OWN", Secret: "own-secret"}, "Cloud",
		storagePassword, true, ""); got.Error != "" {
		t.Fatalf("the owner's own: %+v", got)
	}
	g := Gift{Storage: "Cloud", To: "Ann", From: "Cat", LimitBytes: testGiB,
		Login: storage.Draft{Kind: storage.KindS3, Endpoint: at, Bucket: "theirs", KeyID: "THEIRS", Secret: "their-secret"}}
	if got := a.TrySpace(t.Context(), g); !got.Passed {
		t.Fatalf("hers: %+v", got)
	}
	if got := a.GiveSpace(g); got.Error != "" || len(got.Wrong) != 0 {
		t.Fatalf("giving it: %+v", got)
	}
	bobs := g
	bobs.To, bobs.Login.Bucket, bobs.Login.KeyID, bobs.Login.Secret = "Bob", "bobs", "BOTH", "both-secret"
	if got := a.TrySpace(t.Context(), bobs); got.Passed || len(got.Findings) != 1 || got.Findings[0].What != "This key opens other buckets too: theirs." {
		t.Errorf("his, with a key that opens hers: %+v", got)
	}
	bobs.Login.KeyID, bobs.Login.Secret = "BOBS", "bobs-secret"
	if got := a.TrySpace(t.Context(), bobs); !got.Passed {
		t.Fatalf("his: %+v", got)
	}
	if got := a.GiveSpace(bobs); got.Error != "" || len(got.Wrong) != 0 {
		t.Fatalf("giving him his: %+v", got)
	}
	id := a.Spaces().Spaces[0].ID
	for _, c := range []struct{ key, secret, says string }{
		{"OWN", "own-secret", "This is your own access key"},
		{"OTHER", "other-secret", "This key opens other buckets too"},
		{"BOTH", "both-secret", "This key opens other buckets too: bobs."},
	} {
		if got := a.SetSpaceLogin(t.Context(), id, c.key, c.secret); wrongIn(got.Wrong) != "keyId" || !strings.Contains(inWrong(got.Wrong), c.says) {
			t.Errorf("%s: %+v", c.key, got)
		}
	}
	if got := a.SetSpaceLogin(t.Context(), id, "THEIRS", "their-secret"); got.Error != "" || len(got.Wrong) != 0 {
		t.Errorf("hers once more: %+v", got)
	}
	again := a.InviteAgain(id)
	if again.Code == "" {
		t.Fatalf("inviting again: %+v", again)
	}
	if in, err := invite.Open(desk.letter.data, again.Code, time.Now()); err != nil || in.Login.KeyID != "THEIRS" || in.Login.Secret != "their-secret" {
		t.Errorf("the invitation has the key %s in it, %v", in.Login.KeyID, err)
	}

	// ---- more storage of the owner's own, and a key of hers from when there was nothing else
	more := storage.Draft{Kind: storage.KindS3, Endpoint: at, Bucket: "more", KeyID: "OWN", Secret: "own-secret"}
	if got := a.CheckStorage(t.Context(), more); got.Error != "" || len(got.Wrong) != 0 || len(got.Cautions) != 0 {
		t.Errorf("more storage: %+v", got)
	}
	hers := g.Login
	hers.KeyID, hers.Secret = "OTHER", "other-secret"
	if err := keepLogin(settings(t, a).Spaces[0].URL, hers); err != nil {
		t.Fatal(err)
	}
	if got := a.CheckStorage(t.Context(), more); got.Error != "" || len(got.Cautions) != 1 ||
		!strings.HasPrefix(got.Cautions[0], "Ann's key opens this bucket too, so Ann could delete what is in it. If Ann doesn't need that key") {
		t.Errorf("more storage that her key opens: %+v", got)
	}
}

// Of two people who have the same login, or the same place, each could delete what the other
// has there.
func TestWhatSomebodyElseHasAlready(t *testing.T) {
	newProfile(t)
	hers := storage.Draft{Kind: storage.KindSFTP, Host: "127.0.0.1", User: "ann", Secret: "hers"}
	with := func(change func(*storage.Draft)) storage.Draft { d := hers; change(&d); return d }
	address := func(d storage.Draft) config.Repo {
		t.Helper()
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	folder := filepath.Join(t.TempDir(), "Ann's")
	if err := keepLogin(address(hers).URL, hers); err != nil {
		t.Fatal(err)
	}
	const login, place = "Ann was given this login, and gets in with it until you change its password. Make another one for Bob, or change the " +
		"password and type the new one. If Bob is the same person, type Ann as the name, or take Ann's space off the list under “Spaces you gave” first.",
		"You gave this place to Ann. Take it back first, or use another one for Bob. If Bob is the same person,"
	for name, c := range map[string]struct {
		to          string
		login       storage.Draft
		has         string // where hers is
		over        bool   // whether it was taken back
		wrong, says string
	}{
		"her login":                             {"Bob", hers, address(hers).URL, false, "user", login},
		"her login, for another folder":         {"Bob", with(func(d *storage.Draft) { d.Folder = "bob" }), address(hers).URL, false, "user", login},
		"her login, after that was taken back":  {"Bob", hers, address(hers).URL, true, "user", login},
		"her login, for herself":                {"ANN", hers, address(hers).URL, false, "", ""},
		"with another password":                 {"Bob", with(func(d *storage.Draft) { d.Secret = "his" }), address(hers).URL, false, "", place},
		"with another password, and it is back": {"Bob", with(func(d *storage.Draft) { d.Secret = "his" }), address(hers).URL, true, "", ""},
		"a login of his own":                    {"Bob", with(func(d *storage.Draft) { d.User, d.Secret = "bob", "his" }), address(hers).URL, false, "", ""},
		"her folder":                            {"Bob", storage.Draft{Kind: storage.KindFolder, Path: folder}, strings.ToUpper(folder), false, "", place},
		"her folder, and it is back":            {"Bob", storage.Draft{Kind: storage.KindFolder, Path: folder}, folder, true, "", ""},
	} {
		s := config.Space{To: "Ann", URL: c.has}
		if c.over {
			s.BackAt, s.ClearedAt, s.EmptyAt = time.Now(), time.Now(), time.Now()
		}
		err := taken(&config.Config{Spaces: []config.Space{s}}, Gift{To: c.to, Login: c.login}, address(c.login))
		if (err == nil) != (c.says == "") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err == nil {
			continue
		}
		msg, wrong := told(err)
		if wrongIn(wrong) != c.wrong || !strings.HasPrefix(msg+inWrong(wrong), c.says) {
			t.Errorf("%s: %q, under %q", name, msg+inWrong(wrong), wrongIn(wrong))
		}
	}
}

func TestWhatCameOfTakingBack(t *testing.T) {
	ann := config.Space{To: "Ann"}
	lost := &storage.Problem{Msg: "The connection dropped."}
	for _, c := range []struct {
		taken storage.Taken
		kept  bool
		err   error
		want  string
	}{
		{storage.Taken{}, false, nil, "Ann's space is taken back. There was nothing in it."},
		{storage.Taken{Files: 1, Bytes: 12, Touched: true}, false, nil, "Ann's space is taken back. 1 file, 12 B, was deleted."},
		{storage.Taken{Files: 2, Bytes: 12, Touched: true, Rest: true, Left: 2048}, false, nil, "Ann's space is taken back. 2 files, 12 B, were " +
			"deleted. 2.0 KiB came in meanwhile, from a backup that was still on its way. Take it back again to delete that too."},
		{storage.Taken{Files: 2, Bytes: 12, Touched: true, Older: true}, false, nil, "Ann's space is taken back. 2 files, 12 B, were deleted. " +
			"The bucket keeps older versions, so all of it is still there and takes up room until you delete the bucket."},
		{storage.Taken{Files: 2, Bytes: 12, Touched: true, Binned: true}, false, nil, "Ann's space is taken back. 2 files, 12 B, were deleted. " +
			"Deleted files are in a recycle bin there, and take up room until somebody empties it."},
		{storage.Taken{}, true, errCancelled, "Cancelled. Nothing was deleted, and Ann keeps the space."},
		{storage.Taken{}, false, errCancelled, "Cancelled. Nothing was deleted."},
		{storage.Taken{Files: 9, Bytes: 5 << 30, Touched: true}, false, errCancelled, "Cancelled. 9 files, 5.0 GiB, had been deleted by then. " +
			"Take it back again to delete the rest."},
		{storage.Taken{Touched: true}, false, lost, "The connection dropped. Part of it may be deleted already. Take it back again to delete the rest."},
		{storage.Taken{}, false, lost, "The connection dropped. Nothing was deleted."},
		{storage.Taken{}, false, errors.New("anything else"), "Anything else. Nothing was deleted."},
	} {
		if got := cameOf(ann, c.taken, c.kept, c.err); !strings.EqualFold(got, c.want) {
			t.Errorf("%+v, %v:\n%s\nwant\n%s", c.taken, c.err, got, c.want)
		}
	}
}

// This PC gave a space away before it took over the settings of another.
func TestSpacesGivenBeforeTheStick(t *testing.T) {
	at := func(url, to string, day int) config.Space {
		return config.Space{URL: url, To: to, Repo: "Box", GivenAt: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)}
	}
	next := &config.Config{Spaces: []config.Space{at("one", "Ann", 1), at("two", "Bob", 9)}}
	here := &config.Config{Spaces: []config.Space{at("one", "Ann B.", 5), at("two", "Bo", 5), at("three", "Cy", 5)}}
	keepSpaces(next, here, map[string]string{"Box": "Box-2"})
	var got []string
	for _, s := range next.Spaces {
		got = append(got, s.To+" in "+s.Repo)
	}
	slices.Sort(got)
	if want := []string{"Ann B. in Box-2", "Bob in Box", "Cy in Box-2"}; !slices.Equal(got, want) {
		t.Errorf("given are %q, want %q", got, want)
	}
}
