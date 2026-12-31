package coverage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

const (
	heldOpen = "open: The process cannot access the file because it is being used by another process."
	theirs   = "open: Access is denied."
	broken   = `read \\?\C:\a: Data error (cyclic redundancy check).`
)

func missed(events ...restic.ErrorEvent) (m Missed) {
	for _, e := range events {
		m.Add(e)
	}
	return m
}

func shut(item, message string) restic.ErrorEvent {
	return restic.ErrorEvent{Item: item, Message: message}
}

func away(item string) restic.ErrorEvent {
	return restic.ErrorEvent{Item: item, Message: "not found, so not backed up", Missing: true}
}

func TestWhatABackupMissedIsNamed(t *testing.T) {
	for _, c := range []struct {
		events []restic.ErrorEvent
		want   string
	}{
		{nil, ""},
		{[]restic.ErrorEvent{shut(`C:\a`, heldOpen)},
			`C:\a could not be read, because another program has it open, so it is NOT in this backup`},
		{[]restic.ErrorEvent{shut(`C:\a`, theirs), shut(`C:\b`, theirs)},
			`C:\a and C:\b could not be read, because Windows does not let you read them, so they are NOT in this backup`},
		{[]restic.ErrorEvent{shut(`C:\a`, theirs), shut(`C:\b`, heldOpen), shut(`C:\c`, heldOpen), shut(`C:\d`, heldOpen), shut(`C:\e`, heldOpen)},
			`C:\a could not be read, because Windows does not let you read it, so it is NOT in this backup; ` +
				`C:\b, C:\c, C:\d and 1 more could not be read, because another program has them open, so they are NOT in this backup`},
		// Of a disk that is breaking nobody is told that some program has the file open.
		{[]restic.ErrorEvent{shut(`C:\a`, broken), shut(`C:\b`, broken), shut(`C:\c`, heldOpen)},
			`C:\a and C:\b could not be read (the reason given is “Data error (cyclic redundancy check)”), so they are NOT in this backup; ` +
				`C:\c could not be read, because another program has it open, so it is NOT in this backup`},
		{[]restic.ErrorEvent{shut(`C:\a`, "")}, `C:\a could not be read, so it is NOT in this backup`},
		{[]restic.ErrorEvent{shut("", heldOpen)},
			`1 item could not be read, because another program has it open, so it is NOT in this backup`},
		{[]restic.ErrorEvent{shut("", heldOpen), shut("", heldOpen)},
			`2 items could not be read, because another program has them open, so they are NOT in this backup`},
		{[]restic.ErrorEvent{away(`E:\Photos`), shut(`C:\a`, theirs)},
			`E:\Photos was not found, so it is NOT in this backup — plug the drive in, or add the folder where it is now; ` +
				`C:\a could not be read, because Windows does not let you read it, so it is NOT in this backup`},
	} {
		m := missed(c.events...)
		if got := m.Say(nil); got != c.want {
			t.Errorf("it says %q\nwant    %q", got, c.want)
		}
		if m.Count() != len(c.events) {
			t.Errorf("%q counts as %d", c.want, m.Count())
		}
	}
}

// A drive that thousands of links in a folder lead to is named once, with the links that are to
// be deleted if it is gone for good.
func TestALinkToWhatIsNotThereIsNamed(t *testing.T) {
	var links []Link
	var m Missed
	for i := range 5000 {
		links = append(links, Link{Path: fmt.Sprintf(`C:\Game\%d.pak`, i), Target: fmt.Sprintf(`E:\Mods\%d.pak`, i)})
		m.Add(away(strings.ToLower(links[i].Target))) // Windows: case is not identity
	}
	got := m.Say(links)
	if !strings.HasPrefix(got, `e:\mods\0.pak, e:\mods\1.pak, e:\mods\2.pak and 4997 more were not found`) ||
		strings.Count(got, "is a link to") != 3 || !strings.Contains(got, `. C:\Game\2.pak is a link to e:\mods\2.pak: if that is gone for good, delete the link`) {
		t.Errorf("a backup without them says %q", got)
	}
}

// With no file in it, a backup is no copy of anything, and says what kept them all out.
func TestABackupThatGotNothing(t *testing.T) {
	src := config.Source{Name: "Docs"}
	for _, c := range []struct {
		missed Missed
		want   string
	}{
		{missed(away(`E:\Docs`), shut(`C:\a`, heldOpen)), `Nothing was backed up: E:\Docs — it is not on this disk.`},
		{missed(shut(`C:\a`, heldOpen), shut(`C:\b`, theirs)), `Nothing in Docs was stored: C:\b could not be read, ` +
			`because Windows does not let you read it; C:\a could not be read, because another program has it open. Close it, then back up again.`},
		{missed(shut(`C:\a`, broken)), `Nothing in Docs was stored: C:\a could not be read (the reason given is “Data error (cyclic redundancy check)”).`},
		{missed(shut(`C:\a`, theirs)), `Nothing in Docs was stored: C:\a could not be read, because Windows does not let you read it.`},
		{Missed{}, ""},
	} {
		if got := NothingStored(src, []string{t.TempDir()}, nil, c.missed); !strings.HasPrefix(got, c.want) || c.want == "" && got != "" {
			t.Errorf("it says %q\nwant    %q", got, c.want)
		}
	}
}
