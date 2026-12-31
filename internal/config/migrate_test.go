package config

import (
	"fmt"
	"testing"
)

// This is the exact shape the earlier profile package wrote. Refusing to load it
// would strand the user's repository URLs and secret names.
const legacyJSON = `{
  "restic_binary": "C:\\Users\\X\\AppData\\Local\\Microsoft\\WinGet\\Links\\restic.exe",
  "repos": {
    "personal": {"url": "sftp:storagebox:docs-archive", "backend": "sftp", "secret": "docs-archive"},
    "steam":    {"url": "sftp:storagebox:bulk-archive",    "backend": "sftp", "secret": "bulk-archive"}
  },
  "profiles": {
    "tier-b": {
      "repo": "personal",
      "paths": ["C:\\Program Files (x86)\\Steam\\steamapps\\workshop"],
      "excludes": ["**/htmlcache/**"],
      "tags": ["tier-b"],
      "connections": 6,
      "schedule": "04:00",
      "retention": {"daily": 7, "weekly": 4, "monthly": 12}
    },
    "tier-a": {"repo": "steam", "tags": ["tier-a"], "connections": 6, "retention": {}}
  }
}`

func TestMigrateLegacyKeepsRepos(t *testing.T) {
	c, migrated, err := loadOrMigrate([]byte(legacyJSON), "restic")
	if err != nil {
		t.Fatalf("loadOrMigrate: %v", err)
	}
	if !migrated {
		t.Fatal("legacy config was not recognised as needing migration")
	}

	if len(c.Repos) != 2 {
		t.Fatalf("got %d repos, want the 2 from the old file", len(c.Repos))
	}
	personal, ok := c.Repo("personal")
	if !ok {
		t.Fatal("personal repo lost in migration")
	}
	if personal.URL != "sftp:storagebox:docs-archive" {
		t.Errorf("URL = %q", personal.URL)
	}
	if personal.Secret != "docs-archive" {
		t.Errorf("secret name = %q — the DPAPI entry would no longer be found", personal.Secret)
	}
}

func TestMigrateLegacyMapsProfilesToCategories(t *testing.T) {
	c, _, err := loadOrMigrate([]byte(legacyJSON), "restic")
	if err != nil {
		t.Fatal(err)
	}

	// tier-a carried no paths — the Steam picker supplies them — so it should
	// not become an empty source that looks broken in the UI.
	if len(c.Sources) != 1 {
		t.Fatalf("got %d sources, want 1 (tier-a has no paths)", len(c.Sources))
	}
	s, _ := c.Source(c.Sources[0].ID)
	if s.Category != "irreplaceable" {
		t.Errorf("tier-b mapped to category %q, want irreplaceable", s.Category)
	}
	if s.Priority != PriorityCritical {
		t.Errorf("priority = %q, want critical", s.Priority)
	}
	if len(s.Paths) != 1 || len(s.Excludes) != 1 {
		t.Errorf("paths/excludes lost: %v %v", s.Paths, s.Excludes)
	}
	if c.Settings.Connections != 6 {
		t.Errorf("connections = %d, want 6 carried from the old profile", c.Settings.Connections)
	}
}

func TestCurrentFormatIsNotMigrated(t *testing.T) {
	data := fmt.Sprintf(`{"version":%d,"resticBinary":"restic","repos":[],"categories":[{"id":"x","name":"X"}],"sources":[]}`,
		currentVersion)

	c, migrated, err := loadOrMigrate([]byte(data), "restic")
	if err != nil {
		t.Fatal(err)
	}
	if migrated {
		t.Error("a current-format config was needlessly migrated")
	}
	if len(c.Categories) != 1 {
		t.Errorf("categories = %d", len(c.Categories))
	}
}

// withBulkCategory is the default categories plus a bulk one, as someone
// keeping large replaceable data would set up.
func withBulkCategory() *Config {
	c := withStorage()
	c.Categories = append(c.Categories, Category{
		ID: "large", Name: "Large and replaceable", Repo: "bulk",
		Priority: PriorityBulk, Retention: DefaultFor(PriorityBulk),
	})
	return c
}

func TestResolveInheritsFromCategory(t *testing.T) {
	c := withBulkCategory()
	s := Source{ID: "s", Name: "S", Category: "large"}
	got := c.Resolve(s)

	if got.Repo != "bulk" {
		t.Errorf("repo = %q, want bulk inherited from the category", got.Repo)
	}
	if got.Priority != PriorityBulk {
		t.Errorf("priority = %q, want bulk", got.Priority)
	}
	// Bulk keeps one snapshot: replaceable data has one meaningful state.
	if got.Retention.Daily != 1 || got.Retention.Weekly != 0 {
		t.Errorf("retention = %+v, want one daily only", got.Retention)
	}
}

func TestRunOrderPutsCriticalFirst(t *testing.T) {
	c := withBulkCategory()
	// The paths are here because run order only contains sources that can
	// actually run, and one with no paths cannot. The subject of this test is
	// the ordering.
	c.Sources = []Source{
		{ID: "bulk", Name: "Bulk", Category: "large", Enabled: true, Paths: []string{`C:\b`}},
		{ID: "crit", Name: "Crit", Category: "irreplaceable", Enabled: true, Paths: []string{`C:\c`}},
		{ID: "norm", Name: "Norm", Category: "documents", Enabled: true, Paths: []string{`C:\n`}},
		{ID: "off", Name: "Off", Category: "irreplaceable", Enabled: false, Paths: []string{`C:\o`}},
	}
	order := c.SourcesInRunOrder()

	if len(order) != 3 {
		t.Fatalf("got %d sources, want 3 (disabled excluded)", len(order))
	}
	if order[0].ID != "crit" {
		t.Errorf("first = %q, want crit — a long bulk upload must never delay irreplaceable data", order[0].ID)
	}
	if order[2].ID != "bulk" {
		t.Errorf("last = %q, want bulk", order[2].ID)
	}
}

// The migration keeps the old repositories under their own names, and its
// categories come from Default, which names none. Every one has to end up at a
// repository that exists: a wrong name fails at the first backup, long after
// the migration appeared to succeed.
func TestMigrateRebindsCategoriesToExistingRepos(t *testing.T) {
	c, _, err := loadOrMigrate([]byte(legacyJSON), "restic")
	if err != nil {
		t.Fatal(err)
	}

	exists := map[string]bool{}
	for _, r := range c.Repos {
		exists[r.Name] = true
	}
	if exists["bulk"] {
		t.Fatal("test assumes the legacy config has no repo called bulk")
	}

	for _, cat := range c.Categories {
		if !exists[cat.Repo] {
			t.Errorf("category %q points at missing repo %q", cat.ID, cat.Repo)
		}
	}
}

// Repositories whose names say nothing about what they hold are bound the
// same way every time. They used to be taken in the order a Go map hands them
// over, which changes from run to run, and the first result was saved.
func TestMigrateBindsTheSameWayEveryTime(t *testing.T) {
	const data = `{
  "repos": {
    "zeta":  {"url": "sftp:box:zeta",  "backend": "sftp", "secret": "zeta"},
    "mid":   {"url": "sftp:box:mid",   "backend": "sftp", "secret": "mid"},
    "alpha": {"url": "sftp:box:alpha", "backend": "sftp", "secret": "alpha"}
  },
  "profiles": {
    "one":   {"paths": ["C:\\one"]},
    "two":   {"paths": ["C:\\two"]},
    "three": {"paths": ["C:\\three"]}
  }
}`
	var first *Config
	for i := 0; i < 30; i++ {
		c, migrated, err := loadOrMigrate([]byte(data), "restic")
		if err != nil || !migrated {
			t.Fatalf("migrated %v: %v", migrated, err)
		}
		if first == nil {
			first = c
			if c.Repos[0].Name != "alpha" {
				t.Errorf("repositories in the order %v", c.Repos)
			}
			continue
		}
		for j := range c.Repos {
			if c.Repos[j].Name != first.Repos[j].Name {
				t.Fatalf("run %d put the repositories in another order", i)
			}
		}
		for j := range c.Categories {
			if c.Categories[j].Repo != first.Categories[j].Repo {
				t.Fatalf("run %d bound %q to %q, the first to %q", i,
					c.Categories[j].ID, c.Categories[j].Repo, first.Categories[j].Repo)
			}
		}
		for j := range c.Sources {
			if c.Sources[j].ID != first.Sources[j].ID {
				t.Fatalf("run %d put the sources in another order", i)
			}
		}
	}
}
