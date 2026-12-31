package config

import (
	"slices"
	"strings"
	"testing"
)

func TestAFolderIsRenamedAndKeepsItsBackups(t *testing.T) {
	c := twoStorages()
	if err := c.RenameSource("letters", "  Ann's\r\nletters \t"); err != nil {
		t.Fatal(err)
	}
	if s, ok := c.Source("letters"); !ok || s.Name != "Ann's letters" {
		t.Errorf("it is called %q, under its old ID: %v", s.Name, ok)
	}
	// Two folders may share a name. What tells them apart is their ID.
	if err := c.RenameSource("letters", "Games"); err != nil {
		t.Error(err)
	}
	for name, want := range map[string]string{"": "Type a name.", " \n ": "Type a name.", strings.Repeat("ä", 81): "too long"} {
		if err := c.RenameSource("letters", name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("named %q: %v", name, err)
		}
	}
	if err := c.RenameSource("letters", strings.Repeat("ä", 80)); err != nil {
		t.Errorf("80 characters are not too many, however many bytes they are: %v", err)
	}
	if err := c.RenameSource("gone", "Letters"); err == nil {
		t.Error("a folder that is not there was renamed")
	}
}

// A folder in another category goes by that one in all that it was not given itself.
func TestAFolderMovesIntoAnotherCategory(t *testing.T) {
	c := twoStorages()
	c.Categories[1].Schedule = "04:00"
	if err := c.MoveSource("letters", "games"); err != nil {
		t.Fatal(err)
	}
	rs := c.Resolve(c.Sources[1])
	if c.Sources[1].Repo != "" || rs.Priority != PriorityBulk || rs.Schedule != "04:00" || !slices.Equal(rs.Storages(), []string{"server"}) {
		t.Errorf("among the games it is %+v", rs)
	}

	// What it was given itself goes along.
	c = twoStorages()
	c.Sources[1].Repo, c.Sources[1].Schedule = "drive", "15m"
	if err := c.MoveSource("letters", "games"); err != nil {
		t.Fatal(err)
	}
	if rs = c.Resolve(c.Sources[1]); rs.Schedule != "15m" || !slices.Equal(rs.Storages(), []string{"drive"}) {
		t.Errorf("with some of its own it is %+v", rs)
	}

	for _, to := range []string{"", "gone"} {
		if err := c.MoveSource("letters", to); err == nil {
			t.Errorf("it was put into %q", to)
		}
	}
	if err := c.MoveSource("gone", "docs"); err == nil {
		t.Error("a folder that is not there was moved")
	}
}

// There is nothing of an archived folder on this PC. Were it looked for where its new
// category goes, there would be no way to bring it back.
func TestAnArchivedFolderIsStillLookedForWhereItIs(t *testing.T) {
	c := twoStorages()
	if err := c.SetArchived("letters", ArchivedTo{"server", "aaa"}, ArchivedTo{"drive", "bbb"}); err != nil {
		t.Fatal(err)
	}
	if err := c.MoveSource("letters", "games"); err != nil {
		t.Fatal(err)
	}
	rs := c.Resolve(c.Sources[1])
	if rs.Category != "games" || !slices.Equal(rs.ArchivedIn(), []string{"server", "drive"}) || rs.ArchiveIn("drive") != "bbb" {
		t.Errorf("it is looked for in %v", rs.ArchivedIn())
	}
	// To where it is already is no move, and leaves nothing written down on it.
	c = twoStorages()
	if err := c.SetArchived("letters", ArchivedTo{"server", "aaa"}, ArchivedTo{"drive", "bbb"}); err != nil {
		t.Fatal(err)
	}
	if err := c.MoveSource("letters", "docs"); err != nil || c.Sources[1].Repo != "" {
		t.Errorf("staying where it was has it go to %q: %v", c.Sources[1].Repo, err)
	}
}

func TestCategoriesOfOnesOwn(t *testing.T) {
	c := twoStorages()
	c.Categories[0].Name, c.Categories[1].Name = "Documents", "Games"

	music, err := c.AddCategory(" Music ")
	if err != nil || music.Name != "Music" || music.ID != "cat-music" {
		t.Fatalf("added %+v: %v", music, err)
	}
	// It is worth no less than the others: two copies, and a schedule.
	if got, _ := c.Category(music.ID); got.Repo != "server" || !slices.Equal(got.Also, []string{"drive"}) || got.Schedule == "" || got.Retention.IsZero() {
		t.Errorf("its folders would have less than the others: %+v", got)
	}
	// Its list of storage is its own. Shared, changing one would have changed the other.
	c.Categories[2].Also[0] = "elsewhere"
	if c.Categories[0].Also[0] != "drive" {
		t.Error("changing where it goes changed where the documents go")
	}

	for name, want := range map[string]string{"": "Type a name.", "music": "called Music already", "DOCUMENTS": "called Documents already"} {
		if _, err := c.AddCategory(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("adding %q: %v", name, err)
		}
	}
	if err := c.RenameCategory(music.ID, "Games"); err == nil {
		t.Error("two categories have the same name")
	}
	if err := c.RenameCategory(music.ID, "MUSIC"); err != nil {
		t.Errorf("it may have its own name, written otherwise: %v", err)
	}
	if err := c.RenameCategory("gone", "Films"); err == nil {
		t.Error("a category that is not there was renamed")
	}

	// Names without a letter that an ID can have, and a second one that makes the same.
	a, err := c.AddCategory("Музыка")
	if err != nil || a.ID == "" || a.ID == "cat" {
		t.Errorf("added %+v: %v", a, err)
	}
	b, err := c.AddCategory("Films!")
	d, derr := c.AddCategory("Films?")
	if err != nil || derr != nil || b.ID == d.ID {
		t.Errorf("two have the ID %s: %v, %v", b.ID, err, derr)
	}
}

// Colours tell them apart, for as long as there are some left.
func TestEachCategoryHasAColour(t *testing.T) {
	c := Default("restic")
	seen := map[string]int{}
	for _, name := range []string{"A", "B", "C", "D", "E", "F"} {
		if _, err := c.AddCategory(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, cat := range c.Categories {
		seen[cat.Colour]++
	}
	if len(c.Categories) != 9 || len(seen) != 8 {
		t.Errorf("%d categories have %d colours: %v", len(c.Categories), len(seen), seen)
	}
}

// A folder can name a category that is gone, by a slip of whoever wrote it there. A new one
// of that name does not come by it.
func TestANewCategoryIsEmpty(t *testing.T) {
	c := twoStorages()
	c.Sources[1].Category = "cat-music"
	cat, err := c.AddCategory("Music")
	if err != nil || cat.ID == "cat-music" {
		t.Errorf("it has the ID %s, and Letters in it: %v", cat.ID, err)
	}
}

func TestACategoryGoesAndItsFoldersStay(t *testing.T) {
	c := twoStorages()
	for _, into := range []string{"", "docs", "gone"} {
		if err := c.RemoveCategory("docs", into); err == nil {
			t.Errorf("it was removed, with its folders put into %q", into)
		}
	}
	if got := goes(c); len(c.Categories) != 2 || got != "games: server, letters: server drive" {
		t.Fatalf("what did not go changed something: %s", got)
	}
	if err := c.RemoveCategory("docs", "games"); err != nil {
		t.Fatal(err)
	}
	if got := goes(c); len(c.Categories) != 1 || got != "games: server, letters: server" {
		t.Errorf("with %d categories left, they go to %s", len(c.Categories), got)
	}
	if err := c.RemoveCategory("games", ""); err == nil || !strings.Contains(err.Error(), "only category") {
		t.Errorf("the last one was removed: %v", err)
	}

	// One with nothing in it needs no other.
	c = twoStorages()
	c.Remove("games")
	if err := c.RemoveCategory("games", ""); err != nil || len(c.Categories) != 1 {
		t.Errorf("an empty one: %v", err)
	}
	if err := c.RemoveCategory("gone", "docs"); err == nil {
		t.Error("one that is not there was removed")
	}
}
