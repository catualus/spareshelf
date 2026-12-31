package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Adding a folder asks how important it is and says how much history that
// keeps. The answer used to change nothing: a folder in Documents marked as
// needing one copy kept a year of them, and one marked irreplaceable no more
// than the rest.
func TestAFoldersImportanceDecidesItsHistory(t *testing.T) {
	normal, critical, bulk := DefaultFor(PriorityNormal), DefaultFor(PriorityCritical), DefaultFor(PriorityBulk)
	for _, tc := range []struct {
		name string
		cat  Category
		own  Priority
		keep Retention // the folder's own, set by hand or by an update
		want Retention
	}{
		{"the category's", Category{Priority: PriorityNormal, Retention: normal}, "", Retention{}, normal},
		{"the same as the category's", Category{Priority: PriorityNormal, Retention: normal}, PriorityNormal, Retention{}, normal},
		{"more important", Category{Priority: PriorityNormal, Retention: normal}, PriorityCritical, Retention{}, critical},
		{"less important", Category{Priority: PriorityNormal, Retention: normal}, PriorityBulk, Retention{}, bulk},
		{"normal among the irreplaceable", Category{Priority: PriorityCritical, Retention: critical}, PriorityNormal, Retention{}, normal},
		{"normal among bulk", Category{Priority: PriorityBulk, Retention: bulk}, PriorityNormal, Retention{}, normal},

		// The category's own numbers still count, whichever way it goes.
		{"more important than one that keeps a lot", Category{Priority: PriorityNormal, Retention: Retention{Daily: 30}},
			PriorityCritical, Retention{}, Retention{30, 8, 24}},
		{"less important than one that keeps little", Category{Priority: PriorityCritical, Retention: Retention{3, 2, 0}},
			PriorityNormal, Retention{}, Retention{3, 2, 0}},
		// Never nothing, which would mean everything.
		{"nothing in common", Category{Priority: PriorityNormal, Retention: Retention{0, 4, 12}}, PriorityBulk, Retention{}, bulk},

		{"a category with no numbers", Category{Priority: PriorityCritical}, "", Retention{}, critical},
		{"an importance nobody knows", Category{Priority: PriorityCritical, Retention: critical}, "urgent", Retention{}, critical},
		{"its own numbers", Category{Priority: PriorityNormal, Retention: normal}, PriorityBulk, Retention{2, 3, 4}, Retention{2, 3, 4}},
	} {
		tc.cat.ID = "c"
		c := &Config{Categories: []Category{tc.cat}}
		if got := c.Resolve(Source{Category: "c", Priority: tc.own, Retention: tc.keep}).Retention; got != tc.want {
			t.Errorf("%s: keeps %v, want %v", tc.name, got, tc.want)
		}
	}
}

// One cleanup policy used to cover a whole repository, the most any folder in
// it asked for. Each folder now goes by its own, so the update has to write
// down what they really kept: otherwise the first cleanup after it deletes
// backups that were safe the day before.
func TestUpdatingNeverShortensAFoldersHistory(t *testing.T) {
	const before = `{"version":2, "pc":"DESK",
	"repos":[{"name":"personal"},{"name":"other"}],
	"categories":[
		{"id":"irreplaceable","name":"Irreplaceable","repo":"personal","priority":"critical","retention":{"daily":14,"weekly":8,"monthly":24}},
		{"id":"documents","name":"Documents","repo":"personal","priority":"normal","retention":{"daily":7,"weekly":4,"monthly":12}},
		{"id":"projects","name":"Projects","repo":"other","priority":"normal","retention":{"daily":7,"weekly":4,"monthly":12}},
		{"id":"empty","name":"Nothing in it","repo":"personal","priority":"normal","retention":{"daily":7,"weekly":4,"monthly":12}}],
	"sources":[
		{"id":"tax","category":"irreplaceable","priority":"critical","retention":{"daily":0,"weekly":0,"monthly":0}},
		{"id":"letters","category":"documents","priority":"normal","retention":{"daily":0,"weekly":0,"monthly":0}},
		{"id":"chats","category":"documents","priority":"critical"},
		{"id":"games","category":"documents","priority":"bulk"},
		{"id":"few","category":"documents","retention":{"daily":3,"weekly":0,"monthly":0}},
		{"id":"code","category":"projects","priority":"normal"},
		{"id":"moved","category":"projects","repo":"personal"}]}`

	var old Config
	if err := json.Unmarshal([]byte(before), &old); err != nil {
		t.Fatal(err)
	}
	c, err := Parse([]byte(before))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != currentVersion {
		t.Fatalf("version %d after the update", c.Version)
	}

	// What each really kept, worked out from the file as it was: the most
	// anything in its repository asked for.
	personal, other := Retention{14, 8, 24}, Retention{7, 4, 12}
	was := map[string]Retention{"tax": personal, "letters": personal, "chats": personal, "games": personal,
		"few": personal, "code": other, "moved": personal}
	if len(was) != len(old.Sources) {
		t.Fatal("this test has lost a folder")
	}
	for id, had := range was {
		s, ok := c.Source(id)
		if !ok {
			t.Fatalf("%s is gone", id)
		}
		if !had.Within(s.Retention) {
			t.Errorf("%s kept %v and would keep %v", id, had, s.Retention)
		}
	}

	raw := map[string]Source{}
	for _, s := range c.Sources {
		raw[s.ID] = s
	}
	cats := map[string]Retention{}
	for _, cat := range c.Categories {
		cats[cat.ID] = cat.Retention
	}
	// Shown where it can be changed, and nowhere it makes no difference.
	if cats["documents"] != personal {
		t.Errorf("Documents says it keeps %v; its folders have kept %v", cats["documents"], personal)
	}
	if cats["projects"] != other || cats["empty"] != other {
		t.Errorf("categories that kept what they said were changed: projects %v, empty %v", cats["projects"], cats["empty"])
	}
	for _, id := range []string{"tax", "letters", "code", "chats"} {
		if !raw[id].Retention.IsZero() {
			t.Errorf("%s was given a history of its own, %v, with no need for one", id, raw[id].Retention)
		}
	}
	// An answer that only repeated the category's is not one.
	for _, id := range []string{"tax", "letters", "code"} {
		if raw[id].Priority != "" {
			t.Errorf("%s still has an importance of its own: %q", id, raw[id].Priority)
		}
	}
	for id, want := range map[string]Priority{"chats": PriorityCritical, "games": PriorityBulk} {
		if raw[id].Priority != want {
			t.Errorf("%s was %q and is now %q", id, want, raw[id].Priority)
		}
	}

	// Once: a history lowered afterwards stays lowered.
	for i := range c.Categories {
		c.Categories[i].Retention = other
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := again.Source("letters"); s.Retention != other {
		t.Errorf("lowered to %v, and back to %v on the next start", other, s.Retention)
	}

	// Except where the Spareshelf from before has saved the file since, which
	// drops whose settings they are. What a folder was set to there made no
	// difference to what it kept.
	again.PC = ""
	again.Categories[0].Retention = personal
	again.Upsert(Source{ID: "new", Category: "documents", Priority: PriorityBulk})
	if data, err = json.Marshal(again); err != nil {
		t.Fatal(err)
	}
	if again, err = Parse(data); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"new", "letters"} {
		if s, _ := again.Source(id); !personal.Within(s.Retention) {
			t.Errorf("%s kept %v under the older Spareshelf and would keep %v", id, personal, s.Retention)
		}
	}
}

// A count below zero is how a file edited by hand says "everything", and a
// cleanup takes it for that. The update took it for nothing said, and gave
// those folders the ordinary week, month and year.
func TestAHistoryBelowZeroKeepsEverything(t *testing.T) {
	all := Retention{Daily: -1}
	for _, r := range []Retention{all, {0, 0, -1}, {-1, 4, 12}} {
		week := Retention{Daily: 7}
		if !r.Unlimited() || r.String() != "everything" || !week.Within(r) || r.Within(week) || !r.Within(r) || !r.Within(all) ||
			r.Deeper(week) != r || week.Deeper(r) != r || r.Shallower(week) != week || week.Shallower(r) != week {
			t.Errorf("%+v is not taken for a history of everything", r)
		}
	}

	const before = `{"version":2, "pc":"DESK", "repos":[{"name":"personal"},{"name":"other"}],
	"categories":[
		{"id":"documents","repo":"personal","priority":"normal","retention":{"daily":7,"weekly":4,"monthly":12}},
		{"id":"archives","repo":"personal","priority":"normal","retention":{"daily":-1,"weekly":-1,"monthly":-1}},
		{"id":"elsewhere","repo":"other","priority":"normal","retention":{"daily":-1,"weekly":0,"monthly":0}}],
	"sources":[
		{"id":"letters","category":"documents"},
		{"id":"few","category":"documents","retention":{"daily":3}},
		{"id":"diary","category":"documents","retention":{"daily":-1,"weekly":0,"monthly":0}},
		{"id":"scans","category":"archives"},
		{"id":"photos","category":"elsewhere"}]}`
	c, err := Parse([]byte(before))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"diary", "scans", "photos"} {
		if s, _ := c.Source(id); !s.Retention.Unlimited() {
			t.Errorf("%s was to keep everything, and now keeps %v", id, s.Retention)
		}
	}
	// It says nothing about the folders beside it.
	for _, id := range []string{"letters", "few"} {
		if s, _ := c.Source(id); s.Retention != (Retention{7, 4, 12}) {
			t.Errorf("%s now keeps %v, want the 7 daily, 4 weekly, 12 monthly it had", id, s.Retention)
		}
	}
}

// The built-in folders skipped "build", "target" and the rest without anyone
// being asked, so they stop. A list someone has changed, or chose when adding
// a folder, is theirs.
func TestTheBuiltInFoldersStopSkippingOrdinaryNames(t *testing.T) {
	all := DefaultExcludes()
	for _, k := range Skips() {
		if k.Ordinary {
			all = append(all, k.Patterns...)
		}
	}
	changed := ChangeExcludes(all, nil, []string{FolderPattern("build")})
	c := &Config{Version: 2, Sources: []Source{
		{ID: "documents", Excludes: slices.Clone(all)},
		{ID: "desktop", Excludes: slices.Clone(changed)},
		{ID: "src-house", Excludes: slices.Clone(all)},
	}}
	if !upgrade(c) {
		t.Fatal("nothing was updated")
	}
	if got := c.Sources[0].Excludes; !slices.Equal(got, DefaultExcludes()) {
		t.Errorf("the untouched built-in folder skips %s", strings.Join(got, " "))
	}
	if !slices.Equal(c.Sources[1].Excludes, changed) {
		t.Error("a built-in folder whose list had been changed was changed back")
	}
	if !slices.Equal(c.Sources[2].Excludes, all) {
		t.Error("a folder someone added lost what they chose to skip")
	}
}
