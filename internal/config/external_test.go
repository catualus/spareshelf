package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// serversOwn is storage that a server puts dumps of its database into every night, and
// that is only looked after here.
func serversOwn() Repo {
	return Repo{Name: "server-db", URL: "sftp:box:server-db", Backend: "sftp", Secret: "server-db", Host: "box",
		External: true, KeepWithin: "14d", SnapshotHost: "server", PruneEveryDays: 10, QuietHours: "01:00-02:00"}
}

// Settings of version 1, with two rclone repositories served through append-only
// forced commands.
const versionOneJSON = `{
  "version": 1,
  "resticBinary": "restic",
  "repos": [
    {"name": "personal", "url": "rclone:", "backend": "rclone", "secret": "docs-archive",
     "options": ["rclone.program=ssh -p23 -i C:/k/personal u@u.your-storagebox.de"]},
    {"name": "bulk", "url": "rclone:", "backend": "rclone", "secret": "bulk-archive",
     "options": ["rclone.program=ssh -p23 -i C:/k/bulk u@u.your-storagebox.de"]}
  ],
  "categories": [{"id": "documents", "name": "Documents", "repo": "personal", "priority": "normal"}],
  "sources": [],
  "settings": {"connections": 8, "pruneEveryDays": 30}
}`

func TestUpgradeLeavesTheStorageAlone(t *testing.T) {
	c, migrated, err := loadOrMigrate([]byte(versionOneJSON), "restic")
	if err != nil {
		t.Fatal(err)
	}
	if !migrated || c.Version != currentVersion {
		t.Fatalf("upgraded: %v, to version %d, want %d", migrated, c.Version, currentVersion)
	}
	names := func(c *Config) (out []string) {
		for _, r := range c.Repos {
			out = append(out, r.Name)
		}
		return out
	}
	if !slices.Equal(names(c), []string{"personal", "bulk"}) {
		t.Errorf("the storage is %q", names(c))
	}
	if p, _ := c.Repo("personal"); p.URL != "rclone:" || len(p.Options) != 1 {
		t.Errorf("personal changed: %+v", p)
	}

	// Saved and loaded again, nothing further happens.
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	again, migrated, err := loadOrMigrate(data, "restic")
	if err != nil {
		t.Fatal(err)
	}
	if migrated {
		t.Error("an upgraded config was upgraded again")
	}
	if !slices.Equal(names(again), names(c)) {
		t.Errorf("after a second load the storage is %q", names(again))
	}
}

// Storage that a server backs up to is written into the file by hand, and stays as it was written.
func TestUpgradeKeepsAServersStorage(t *testing.T) {
	in := strings.Replace(versionOneJSON, `"repos": [`,
		`"repos": [{"name": "server-db", "url": "sftp:elsewhere:db", "secret": "mine", "external": true,
		  "keepWithin": "90d", "snapshotHost": "h"},`, 1)
	c, _, err := loadOrMigrate([]byte(in), "restic")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Repo("server-db"); !r.External || r.KeepWithin != "90d" || r.SnapshotHost != "h" || r.URL != "sftp:elsewhere:db" || r.Secret != "mine" {
		t.Errorf("it came out as %+v", r)
	}
	for _, cat := range c.Categories {
		if r, _ := c.Repo(cat.Repo); r.External {
			t.Errorf("category %q goes to it", cat.ID)
		}
	}
}

// The guard has to hold however a source ends up pointing at the repository —
// directly, or through its category.
func TestNothingIsBackedUpIntoAnExternalRepo(t *testing.T) {
	c := withStorage()
	c.Repos = append(c.Repos, serversOwn())
	c.Categories = append(c.Categories, Category{ID: "db", Name: "DB", Repo: "server-db", Priority: PriorityNormal})
	c.Sources = []Source{
		{ID: "direct", Category: "documents", Repo: "server-db", Enabled: true, Paths: []string{`C:\a`}},
		{ID: "via-category", Category: "db", Enabled: true, Paths: []string{`C:\b`}},
		{ID: "fine", Category: "documents", Enabled: true, Paths: []string{`C:\c`}},
	}
	for _, id := range []string{"direct", "via-category"} {
		s, _ := c.Source(id)
		why := c.BackupBlocker(s)
		if why == "" {
			t.Errorf("%s: a source targeting server-db was allowed to back up", id)
		} else if !strings.Contains(why, "server-db") {
			t.Errorf("%s: the reason should name the repository, got %q", id, why)
		}
	}
	order := c.SourcesInRunOrder()
	if len(order) != 1 || order[0].ID != "fine" {
		var ids []string
		for _, s := range order {
			ids = append(ids, s.ID)
		}
		t.Errorf("run order = %v, want [fine]", ids)
	}
}

func TestFirstBackupRepoSkipsExternal(t *testing.T) {
	c := &Config{Repos: []Repo{serversOwn(), {Name: "personal"}}}
	if got := c.FirstBackupRepo(); got != "personal" {
		t.Errorf("got %q, want personal", got)
	}
	if got := (&Config{Repos: []Repo{serversOwn()}}).FirstBackupRepo(); got != "" {
		t.Errorf("with only an external repository, got %q, want none", got)
	}
}

func TestExternalPolicyRequiresHostAndWindow(t *testing.T) {
	r := serversOwn()
	if err := r.ExternalPolicy(); err != nil {
		t.Fatal(err)
	}
	noHost := r
	noHost.SnapshotHost = ""
	if noHost.ExternalPolicy() == nil {
		t.Error("a policy without a host filter was accepted")
	}
	noWindow := r
	noWindow.KeepWithin = " "
	if noWindow.ExternalPolicy() == nil {
		t.Error("a policy without keepWithin was accepted")
	}
	if (Repo{Name: "personal"}).ExternalPolicy() == nil {
		t.Error("an ordinary repository was given an external policy")
	}
}
