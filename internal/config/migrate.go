package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
)

// legacy is the first shape the settings had, from before they had a version.
// Repos and profiles were maps keyed by name; the current model uses ordered
// slices so the UI can present a stable order and so a repository can carry a
// display name distinct from its key.
type legacy struct {
	ResticBinary string `json:"restic_binary"`
	Repos        map[string]struct {
		URL     string `json:"url"`
		Backend string `json:"backend"`
		Secret  string `json:"secret"`
	} `json:"repos"`
	Profiles map[string]struct {
		Repo        string   `json:"repo"`
		Paths       []string `json:"paths"`
		Excludes    []string `json:"excludes"`
		Tags        []string `json:"tags"`
		Connections int      `json:"connections"`
		Schedule    string   `json:"schedule"`
		Retention   struct {
			Daily   int `json:"daily"`
			Weekly  int `json:"weekly"`
			Monthly int `json:"monthly"`
		} `json:"retention"`
	} `json:"profiles"`
}

// migrateLegacy converts an old configuration, preserving the repositories and
// any configured paths.
//
// This exists because refusing to start on a config the user already has is the
// worst possible response to our own format change — the repositories in that
// file are the only record of where their backups live.
func migrateLegacy(data []byte, resticFallback string) (*Config, bool) {
	var old legacy
	if err := json.Unmarshal(data, &old); err != nil {
		return nil, false
	}
	// A legacy file is recognisable by having profiles or map-shaped repos and
	// no version field.
	if len(old.Repos) == 0 && len(old.Profiles) == 0 {
		return nil, false
	}

	bin := old.ResticBinary
	if bin == "" {
		bin = resticFallback
	}
	c := Default(bin)
	c.PC = ""       // load fills it in; the file may be another PC's (see Parse)
	c.Sources = nil // rebuilt from the old profiles below

	// Repositories carry over verbatim; their URLs and secret names are the
	// things that must not be lost.
	//
	// In order of name, not in the order the map hands them over. That order
	// is random, and rebindRepos falls back to the first repository for any
	// category it cannot place by name, so the same file could bind documents
	// to one repository on one start and to another on the next — and the
	// first result is saved straight away.
	if len(old.Repos) > 0 {
		c.Repos = nil
		for _, name := range sortedKeys(old.Repos) {
			r := old.Repos[name]
			c.Repos = append(c.Repos, Repo{Name: name, URL: r.URL, Backend: r.Backend, Secret: r.Secret})
		}
	}

	// The profiles from before the first public version map onto categories: "tier-b"
	// was irreplaceable data, "tier-a" was bulk data.
	for _, name := range sortedKeys(old.Profiles) {
		p := old.Profiles[name]
		if len(p.Paths) == 0 {
			continue // a profile with no paths has nothing to back up
		}
		cat := "documents"
		prio := PriorityNormal
		switch name {
		case "tier-b":
			cat, prio = "irreplaceable", PriorityCritical
		case "tier-a":
			cat, prio = "documents", PriorityBulk
		}
		c.Sources = append(c.Sources, Source{
			ID:        NewID("src", name),
			Name:      displayName(name),
			Kind:      KindFolder,
			Category:  cat,
			Paths:     p.Paths,
			Excludes:  p.Excludes,
			Tags:      p.Tags,
			Enabled:   true,
			Repo:      p.Repo,
			Priority:  prio,
			Schedule:  p.Schedule,
			Retention: Retention{Daily: p.Retention.Daily, Weekly: p.Retention.Weekly, Monthly: p.Retention.Monthly},
		})
	}

	if old.Profiles["tier-b"].Connections > 0 {
		c.Settings.Connections = old.Profiles["tier-b"].Connections
	}
	rebindRepos(c)
	// Through the same upgrades as any version-1 file, rather than assuming
	// Default's repositories survived — the old repositories replaced them.
	c.Version = 1
	upgrade(c)
	return c, true
}

// currentVersion is the configuration format this build writes.
//
//	1  the category/source model
//	2  storage that another machine backs up to, and is only looked after here
//	3  each folder keeps its own history, and the built-in folders stop
//	   skipping ordinary names
//	4  a folder can go to several storages, and be archived in several
//
// Whatever an older Spareshelf must not lose raises it. Since 4, one that meets a
// higher number than its own leaves the file alone, see NewerError.
const currentVersion = 4

// NewerError is a settings file that a newer Spareshelf has saved.
//
// This one would leave out what it does not know at its next save, and the
// newer one, installed again, would not notice: a folder that went to two
// places went to one of them from then on. So such a file is not used at all.
// Nothing in it changes, and nothing is backed up by it.
type NewerError struct{ Version int }

func (e *NewerError) Error() string {
	return "a newer Spareshelf has saved these settings, and this one would lose what it doesn't know of them. " +
		"Install the newer one again"
}

// upgrade brings a current-format config up to currentVersion, reporting
// whether anything changed so the caller knows to save it.
//
// Each step runs once, keyed on the version rather than on whether its result
// is already present: a step that did so again would undo the user's own edit
// on every start.
func upgrade(c *Config) bool {
	changed := false
	if c.Version < 3 {
		keepWhatWasKept(c)
		stopSkippingOrdinaryNames(c)
		c.Version = 3
		changed = true
	}
	if c.Version < 4 {
		c.Version = 4 // nothing in it changes: a folder without further storages has none
		changed = true
	}
	return changed
}

// keepWhatWasKept writes down how much history each folder really had, before
// the cleanup starts going by it.
//
// Until version 3 one policy covered a whole repository: the most that any
// folder in it asked for. What a category said it kept was true only of the one
// that kept the most, and the rest quietly kept that too. Going by their own
// smaller numbers from one update to the next would have deleted months of
// backups nobody had been asked about. So the numbers are raised to what was in
// effect, where they can be seen in Settings and lowered on purpose.
func keepWhatWasKept(c *Config) {
	// What a folder asked for then: its importance made no difference.
	asked := func(s Source) Retention {
		if !s.Retention.IsZero() {
			return s.Retention
		}
		if cat, ok := c.Category(s.Category); ok && !cat.Retention.IsZero() {
			return cat.Retention
		}
		return DefaultFor(c.Resolve(s).Priority)
	}
	kept := map[string]Retention{} // by repository
	for _, s := range c.Sources {
		// One that asked for everything had it only where all of them did, and
		// goes on asking: the rest are not to keep everything on its account.
		if a := asked(s); !a.Unlimited() {
			repo := c.Resolve(s).Repo
			kept[repo] = kept[repo].Deeper(a)
		}
	}

	// On the category first, which is where Settings shows it.
	for i := range c.Categories {
		cat := &c.Categories[i]
		for _, s := range c.Sources {
			if s.Category == cat.ID && s.Retention.IsZero() && c.Resolve(s).Repo == cat.Repo {
				cat.Retention = cat.Retention.Deeper(kept[cat.Repo])
			}
		}
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		// Adding a folder stored an answer even when it was only the one already
		// selected. Left as an importance of its own, it would hold the folder
		// back the day its category is made more important.
		if cat, ok := c.Category(s.Category); ok && s.Priority.order() == cat.Priority.order() {
			s.Priority = ""
		}
		// And on the folder, where its category's is not enough: it has a
		// history of its own, or is in another repository, or was marked as
		// mattering less, which had no effect until now.
		if now, had := c.Resolve(*s).Retention, kept[c.Resolve(*s).Repo]; !had.Within(now) {
			s.Retention = now.Deeper(had)
		}
	}
}

// stopSkippingOrdinaryNames takes the folder names people use themselves out
// of what the built-in Documents, Desktop and Pictures skip (see ordinaryDirs).
//
// Only where all of them are still there, which is how every install had them
// without being asked. A list someone has changed is an answer, and so is one
// chosen when a folder was added: those stay, and can be seen and changed on the
// folder's page.
func stopSkippingOrdinaryNames(c *Config) {
	var ordinary []string
	for _, k := range Skips() {
		if k.Ordinary {
			ordinary = append(ordinary, k.Patterns...)
		}
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.ID != "documents" && s.ID != "desktop" && s.ID != "pictures" {
			continue
		}
		untouched := !slices.ContainsFunc(ordinary, func(p string) bool { return !slices.Contains(s.Excludes, p) })
		if untouched {
			s.Excludes = ChangeExcludes(s.Excludes, nil, ordinary)
		}
	}
}

// rebindRepos points every category and source at a repository that exists.
//
// The categories are Default's, which name none, and the repositories are the
// old file's, under whatever it called them. A source left pointing at one that
// is not there fails the first time it is used, long after the migration looked
// successful.
func rebindRepos(c *Config) {
	// External repositories are not candidates: nothing is ever backed up into
	// one, so a category bound to it is a category that cannot run.
	var repos []Repo
	for _, r := range c.Repos {
		if !r.External {
			repos = append(repos, r)
		}
	}
	if len(repos) == 0 {
		return
	}
	exists := make(map[string]bool, len(repos))
	for _, r := range repos {
		exists[r.Name] = true
	}

	// Prefer a repository whose name suggests bulk storage for bulk categories,
	// so bulk data does not land in the same repo as documents purely by
	// alphabetical accident.
	bulk := repos[0].Name
	for _, r := range repos {
		n := strings.ToLower(r.Name)
		if strings.Contains(n, "bulk") {
			bulk = r.Name
			break
		}
	}
	general := repos[0].Name
	for _, r := range repos {
		if strings.Contains(strings.ToLower(r.Name), "personal") {
			general = r.Name
			break
		}
	}

	for i := range c.Categories {
		if exists[c.Categories[i].Repo] {
			continue
		}
		if c.Categories[i].Priority == PriorityBulk {
			c.Categories[i].Repo = bulk
		} else {
			c.Categories[i].Repo = general
		}
		// Said where it can be found again: a guess about where a category's
		// backups go is one to be able to check.
		log.Printf("config: the old configuration does not say where category %q goes; it uses repository %q",
			c.Categories[i].ID, c.Categories[i].Repo)
	}
	for i := range c.Sources {
		if c.Sources[i].Repo != "" && !exists[c.Sources[i].Repo] {
			c.Sources[i].Repo = "" // fall back to the category's, now valid
		}
	}
}

// sortedKeys is a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func displayName(profile string) string {
	switch profile {
	case "tier-b":
		return "Irreplaceable data"
	case "tier-a":
		return "Game archives"
	default:
		return profile
	}
}

// errBlank is a configuration that can be read and says nothing. Spareshelf never
// writes one: the categories are always there. Taken for one with every folder
// removed, it was saved over the last good copy, and there was no way back.
var errBlank = errors.New("there is nothing in it")

// loadOrMigrate parses a config file in either format, upgrading and rewriting
// the file when it is the old one.
func loadOrMigrate(data []byte, resticFallback string) (*Config, bool, error) {
	// Some editors begin a file with an invisible mark, which is not JSON.
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	// Asked by itself: something else in a newer file may be of another kind
	// than here, and that file is no broken one.
	var format struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &format) == nil && format.Version > currentVersion {
		return nil, false, &NewerError{Version: format.Version}
	}
	var c Config
	err := json.Unmarshal(data, &c)
	if err != nil || c.Version == 0 && len(c.Categories) == 0 {
		if migrated, ok := migrateLegacy(data, resticFallback); ok {
			return migrated, true, nil
		}
	}
	// Not the old shape either — report the original parse failure, which is
	// more useful than a migration error for a hand-edited file.
	if err != nil {
		return nil, false, fmt.Errorf("parse config: %w", err)
	}
	if len(c.Sources)+len(c.Repos)+len(c.Categories) == 0 && c.Keys == nil {
		return nil, false, errBlank
	}
	return &c, upgrade(&c), nil
}
