package config

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Default is the configuration a fresh install starts from.
//
// It protects the user's own files out of the box and does not wait to be
// configured. Every backup product that works arrives already backing
// something up, because the ones that ask you to choose first are the ones
// people leave half-set-up for a year and then discover on the day it mattered.
//
// Where they go is the one thing it cannot know, so there is no storage until one
// is added. The first is where every category puts its folders, and until then
// each of them says that is what it is waiting for (see Config.BackupBlocker).
//
// The categories encode the judgement this tool is opinionated about: data only
// you have gets the deepest history and the first turn.
func Default(resticBinary string) *Config {
	at := places()
	return &Config{
		Version:      currentVersion,
		ResticBinary: resticBinary,
		PC:           NewPC(),
		Settings:     DefaultSettings(),

		Repos: []Repo{},

		Categories: []Category{
			{
				ID: "irreplaceable", Name: "Irreplaceable", Colour: "#e0b054", Icon: "shield",
				Priority: PriorityCritical, Schedule: "1h",
				Retention: DefaultFor(PriorityCritical),
			},
			{
				ID: "documents", Name: "Documents", Colour: "#6aa9ff", Icon: "file",
				Priority: PriorityNormal, Schedule: "1h",
				Retention: DefaultFor(PriorityNormal),
			},
			{
				ID: "projects", Name: "Projects", Colour: "#57c98a", Icon: "code",
				Priority: PriorityNormal, Schedule: "1h",
				Retention: DefaultFor(PriorityNormal),
			},
		},

		Sources: []Source{
			// The user's own files come first and are on by default. These are
			// the folders whose loss is unrecoverable and which no service will
			// hand back, so a fresh install starts protecting them rather than
			// waiting to be told to.
			{
				ID: "documents", Name: "Documents", Kind: KindFolder,
				Category: "documents", Enabled: true,
				Paths:    []string{at["documents"]},
				Excludes: DefaultExcludes(),
			},
			{
				ID: "desktop", Name: "Desktop", Kind: KindFolder,
				Category: "documents", Enabled: true,
				Paths:    []string{at["desktop"]},
				Excludes: DefaultExcludes(),
			},
			{
				ID: "pictures", Name: "Pictures", Kind: KindFolder,
				Category: "documents", Enabled: true,
				Paths:    []string{at["pictures"]},
				Excludes: DefaultExcludes(),
			},
		},
	}
}

// ownFolder is where Windows has one of the user's own folders. OneDrive moves
// them into its own once it is told to back them up, which Windows offers from
// the first day on, and what is left under the old name is empty or gone: a new
// install backed that up, every hour, and said that all was well.
//
// Whoever gives this program a home of its own in the environment, as the tests
// do, gets the folders in there and never the real ones.
func ownFolder(id *windows.KNOWNFOLDERID, name string) string {
	home, _ := filepath.Abs(homeDir())
	profile, err := knownFolder(windows.FOLDERID_Profile)
	if err == nil && strings.EqualFold(filepath.Clean(profile), home) {
		if at, err := knownFolder(id); err == nil {
			return at
		}
	}
	return filepath.Join(home, name)
}

// knownFolder asks Windows for one of its folders. A test answers for it.
var knownFolder = func(id *windows.KNOWNFOLDERID) (string, error) {
	return windows.KnownFolderPath(id, windows.KF_FLAG_DEFAULT)
}

func homeDir() string {
	if h, err := userHome(); err == nil {
		return h
	}
	return `C:\Users\Default`
}

func userHome() (string, error) { return os.UserHomeDir() }
