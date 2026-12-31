// Package report aggregates everything the dashboard shows.
//
// It is deliberately tolerant: a repository that cannot be reached, a storage
// host that does not answer, or a missing history file each degrade one section
// rather than failing the whole dashboard. A backup tool whose status screen
// goes blank when the network hiccups is worse than useless, because the user
// cannot tell a connectivity problem from a data problem.
package report

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// RepoUsage is one repository's contribution to storage.
type RepoUsage struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	Bytes         int64  `json:"bytes"`
	Snapshots     int64  `json:"snapshots"`
	CapacityBytes int64  `json:"capacityBytes"`
	Reachable     bool   `json:"reachable"`
	// Error is why it gave no answer, in words for whoever reads Home, and FailedAt when
	// that was.
	Error    string    `json:"error,omitempty"`
	FailedAt time.Time `json:"-"`
	// Absent is the drive it is on, "the drive BACKUP", while that is not
	// plugged in. Error says so too, but it is no failure.
	Absent string `json:"absent,omitempty"`
	// Needs is what opens it and was never given to this PC, "password" for
	// one. Trying again brings nothing until it is.
	Needs string `json:"needs,omitempty"`
	// NotFound is that nothing answered at its address, or that there are no backups there.
	// It can be somewhere else by now.
	NotFound bool `json:"notFound,omitempty"`
	// Host is the server whose own figure is in Dashboard.Host. For one without
	// it, FreeBytes and TotalBytes are the drive's or the shared folder's, and
	// zero where nobody can say, as in a bucket.
	Host       string `json:"host,omitempty"`
	FreeBytes  int64  `json:"freeBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	// LentBy is whose storage it is, where somebody gave this PC a part of
	// theirs, and LimitBytes how much of it. Bytes is then everything that lies
	// there, which is what the limit is about.
	LentBy     string `json:"lentBy,omitempty"`
	LimitBytes int64  `json:"limitBytes,omitempty"`
	// Stopped is that they let nothing more be stored there, and TakenBack that they have
	// taken it back and deleted what was in it, which this read was the first to find out.
	Stopped   bool `json:"stopped,omitempty"`
	TakenBack bool `json:"-"`
	// MeasuredAt is when Bytes and Snapshots were read from the repository.
	MeasuredAt time.Time `json:"measuredAt,omitzero"`
	// Remembered means this read got no answer, so Bytes and Snapshots are
	// the last ones that did, from MeasuredAt. A repository that times out
	// keeps the size it had a moment ago; reporting 0 B instead read as
	// backups gone.
	Remembered bool `json:"remembered,omitempty"`
}

// HostUsage is what the storage server itself reports, which is more honest
// than summing restic's accounting — it includes overhead restic does not know
// about, and it is the number that runs out.
type HostUsage struct {
	Host       string `json:"host"`
	TotalBytes int64  `json:"totalBytes"`
	UsedBytes  int64  `json:"usedBytes"`
	FreeBytes  int64  `json:"freeBytes"`
	Available  bool   `json:"available"`
	// MeasuredAt and Remembered mean what they do on RepoUsage.
	MeasuredAt time.Time `json:"measuredAt,omitzero"`
	Remembered bool      `json:"remembered,omitempty"`
}

// Storage is the part of the dashboard read from the storage: the slow part,
// which the caller keeps between runs and hands back through Options.
type Storage struct {
	Host  HostUsage   `json:"host"`
	Repos []RepoUsage `json:"repos"`
}

// Options are what Build may fall back on.
type Options struct {
	// Last is the storage figures from an earlier Build, served for a
	// repository or host that does not answer this time.
	Last *Storage
	// Offline skips the storage altogether and serves Last, so a screen can
	// open on figures in milliseconds while the real read takes a minute.
	Offline bool
	// Silent is the storage in the network that gave no answer when it was last needed.
	Silent map[string]bool
}

// CategoryUsage is storage attributed to a category.
type CategoryUsage struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Colour string `json:"colour"`
	Bytes  int64  `json:"bytes"`
	// Sources counted, so the UI can say "3 sources, 40 GiB".
	Sources int `json:"sources"`
}

// Protection is one source's answer to "is this safe right now".
type Protection struct {
	SourceID   string `json:"sourceId"`
	Name       string `json:"name"`
	Category   string `json:"category"`
	Priority   string `json:"priority"`
	Enabled    bool   `json:"enabled"`
	BytesTotal int64  `json:"bytesTotal"`
	// Archived sources are kept, not backed up; Scheduled is false for one
	// that backs up only when asked. Neither has a "how far behind".
	Archived  bool `json:"archived"`
	Scheduled bool `json:"scheduled"`
	// Missing is AllMissing for a source that is not on this PC now, though it is to be, and
	// SomeMissing for one with a path that is not. The application fills it in: it can take
	// a while to find out.
	Missing string `json:"missing,omitempty"`

	// Copy is the answer: as good as the best of its backups, whose storage is Repo.
	Copy
	// Copies is every one of them, one for each storage that it goes to.
	Copies []Copy `json:"copies"`
}

// See Protection.Missing.
const (
	AllMissing  = "all"
	SomeMissing = "some"
)

// Dashboard is the whole status screen in one value.
type Dashboard struct {
	Host       HostUsage       `json:"host"`
	Repos      []RepoUsage     `json:"repos"`
	Categories []CategoryUsage `json:"categories"`
	Protection []Protection    `json:"protection"`
	Recent     []history.Run   `json:"recent"`

	ProtectedCount int `json:"protectedCount"`
	OverdueCount   int `json:"overdueCount"`
	FailingCount   int `json:"failingCount"`
	// PartialCount is sources whose last run left something out. They are
	// not counted as protected: a file that is always open is never in any
	// backup, however green the run looks.
	PartialCount int   `json:"partialCount"`
	StoredBytes  int64 `json:"storedBytes"`

	GeneratedAt time.Time `json:"generatedAt"`
}

// Build assembles the dashboard. ctx bounds every remote call so a hung SSH
// connection cannot freeze the UI.
func Build(ctx context.Context, cfg *config.Config, opt Options) Dashboard {
	d := Dashboard{GeneratedAt: time.Now()}

	// Each repository's stats means spawning restic, opening an SSH connection
	// and waiting for a round trip to the storage box. Done one after another
	// that is seconds of dead time per repository, and it is the single largest
	// reason this screen used to feel slow. They do not depend on each other,
	// so they run together.
	// External repositories are left out. The dashboard answers "is what
	// Spareshelf stores safe?", and another machine's repository is neither part
	// of that answer nor something it should raise a banner about. Of one that
	// its owner took back there is nothing left to read.
	var repos []config.Repo
	for _, r := range cfg.Repos {
		if !r.External && r.TakenBack == nil {
			repos = append(repos, r)
		}
	}

	// The host's own figure is read alongside the stats rather than after
	// them. Read after, it shared their deadline, so a repository slow enough
	// to time out took the host's figure down with it.
	// The first repository with a host answers for the box; several
	// repositories usually share one.
	host := ""
	for _, r := range repos {
		if r.Host != "" {
			host = r.Host
			break
		}
	}
	hostDone := make(chan HostUsage, 1)
	if host != "" && !opt.Offline {
		go func() { hostDone <- hostUsage(ctx, host) }()
	} else {
		hostDone <- HostUsage{Host: host}
	}

	usage := make([]RepoUsage, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		usage[i] = RepoUsage{Name: r.Name, URL: r.URL, CapacityBytes: r.CapacityBytes, Host: r.Host,
			LentBy: r.LentBy, LimitBytes: r.LimitBytes, Stopped: r.Stopped}
		if opt.Offline {
			continue
		}
		wg.Add(1)
		go func(u *RepoUsage, r config.Repo) {
			defer wg.Done()
			if err := measure(ctx, cfg, r, u); err != nil {
				u.failed(err)
			}
		}(&usage[i], r)
	}
	wg.Wait()

	last := map[string]RepoUsage{}
	if opt.Last != nil {
		for _, u := range opt.Last.Repos {
			if !u.MeasuredAt.IsZero() {
				last[u.Name] = u
			}
		}
	}

	byRepo := map[string]int64{}
	for i, r := range repos {
		u := usage[i]
		if p, ok := last[r.Name]; ok && !u.Reachable {
			u.Bytes, u.Snapshots, u.MeasuredAt, u.Remembered = p.Bytes, p.Snapshots, p.MeasuredAt, true
			u.FreeBytes, u.TotalBytes = p.FreeBytes, p.TotalBytes
		}
		if u.Reachable || u.Remembered {
			byRepo[r.Name] = u.Bytes
			d.StoredBytes += u.Bytes
		}
		d.Repos = append(d.Repos, u)
	}

	d.Host = <-hostDone
	if !d.Host.Available && opt.Last != nil {
		if p := opt.Last.Host; p.Available && p.Host == host {
			p.Remembered = true
			d.Host = p
		}
	}

	d.Categories = categoryUsage(cfg, byRepo)
	d.FromHistory(cfg, opt.Silent)
	return d
}

// FromHistory fills in how every folder stands and what ran last. No storage is asked for
// that, so it can be done again as soon as something has changed. See TakeLook for silent.
func (d *Dashboard) FromHistory(cfg *config.Config, silent map[string]bool) {
	d.Protection, d.ProtectedCount, d.OverdueCount, d.FailingCount, d.PartialCount = protection(cfg, silent)
	if log, err := history.Default(); err == nil {
		if runs, err := log.Recent(0); err == nil {
			d.Recent = history.Quiet(runs, 25)
			d.Repos = answered(d.Repos, runs)
		}
	}
}

// answered takes back why a storage gave no answer where something has been done with it
// since. A backup had just gone there, and Home said that it can't be opened for as long as
// it took to read the figures of them all again.
func answered(repos []RepoUsage, runs []history.Run) []RepoUsage {
	repos = slices.Clone(repos) // Home may be showing the ones it was given
	for i := range repos {
		u := &repos[i]
		if u.Error != "" && slices.ContainsFunc(runs, func(r history.Run) bool {
			spoke := r.Outcome == history.OutcomeSuccess && !r.Unchanged || r.Outcome == history.OutcomePartial || r.Damaged
			return spoke && r.Repo == u.Name && r.Started.Add(r.Duration).After(u.FailedAt)
		}) {
			u.Error, u.Absent, u.Needs, u.NotFound = "", "", "", false
		}
	}
	return repos
}

// failed notes why the repository gave no figures.
func (u *RepoUsage) failed(err error) {
	u.Error, u.FailedAt = err.Error(), time.Now()
	var absent *storage.AbsentError
	var secret *storage.NoSecretError
	var closed *storage.ClosedError
	switch {
	case errors.As(err, &closed):
		u.TakenBack = closed.TakenBack
	case errors.As(err, &absent):
		u.Absent = absent.Drive
	case errors.As(err, &secret):
		u.Needs = secret.What
	default:
		// Home shows it to people who have never heard of restic. What restic said, and
		// ssh before it, is for the log.
		log.Printf("home: %s: %v", u.Name, err)
		u.NotFound = restic.Unanswered(u.Error) || restic.IsMissing(err)
		u.Error = restic.Explain(u.Error)
	}
}

// measure asks a repository how much it holds, and the drive it is on how much
// more would fit.
func measure(ctx context.Context, cfg *config.Config, r config.Repo, u *RepoUsage) error {
	repo, err := storage.Open(cfg, r)
	if err != nil {
		return err
	}
	st, err := repo.Stats(ctx, "raw-data")
	if err != nil {
		return storage.WhyGone(ctx, r, repo, err)
	}
	u.Bytes, u.Snapshots = st.TotalSize, st.SnapshotsCount
	if r.LentBy != "" {
		held, terms, err := storage.Held(ctx, r, repo)
		if err != nil {
			return err
		}
		// They still open, so what was taken back is not deleted yet.
		u.Bytes, u.LentBy, u.LimitBytes, u.Stopped = held, terms.Owner, terms.LimitBytes, terms.Stopped || terms.TakenBack
	}
	u.Reachable, u.MeasuredAt = true, time.Now()
	r.URL = repo.URL // under the letter its drive has today
	if folder := r.Folder(); folder != "" && r.Host == "" {
		u.FreeBytes, u.TotalBytes = storage.Space(folder)
	}
	return nil
}

// hostUsage reads df from the storage server over its SSH alias.
//
// Storage Boxes expose a restricted shell where df works, and that figure
// includes snapshot overhead restic has no visibility into. Failure is silent
// by design: the dashboard still renders from restic's own numbers.
func hostUsage(ctx context.Context, host string) HostUsage {
	out := HostUsage{Host: host}

	// df on a storage server has been seen to take 12 seconds, so 15 was too close.
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, "ssh",
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, "df")
	hideConsole(cmd)
	data, err := cmd.Output()
	if err != nil {
		return out
	}

	// Filesystem 1K-blocks Used Available Use% Mounted
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] == "1K-blocks" {
			continue
		}
		total, err1 := strconv.ParseInt(f[1], 10, 64)
		used, err2 := strconv.ParseInt(f[2], 10, 64)
		avail, err3 := strconv.ParseInt(f[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		out.TotalBytes, out.UsedBytes, out.FreeBytes = total*1024, used*1024, avail*1024
		out.Available = true
		out.MeasuredAt = time.Now()
		return out
	}
	return out
}

// categoryUsage attributes repository bytes to categories.
//
// restic cannot tell us how much of a repository belongs to one source, because
// deduplication means the question has no single answer — a block shared by two
// sources belongs to both. So a repository's size is split across its
// categories in proportion to how many sources each contributes, and one that
// goes to several contributes to each. That is an estimate, and the UI labels it
// as one rather than implying precision restic cannot provide.
func categoryUsage(cfg *config.Config, byRepo map[string]int64) []CategoryUsage {
	type acc struct {
		sources int
		perRepo map[string]int
	}
	counts := map[string]*acc{}
	repoTotals := map[string]int{}

	for _, s := range cfg.Sources {
		if !s.Enabled {
			continue
		}
		rs := cfg.Resolve(s)
		a, ok := counts[rs.Category]
		if !ok {
			a = &acc{perRepo: map[string]int{}}
			counts[rs.Category] = a
		}
		a.sources++
		for _, repo := range rs.Storages() {
			a.perRepo[repo]++
			repoTotals[repo]++
		}
	}

	var out []CategoryUsage
	for _, cat := range cfg.Categories {
		cu := CategoryUsage{ID: cat.ID, Name: cat.Name, Colour: cat.Colour}
		if a, ok := counts[cat.ID]; ok {
			cu.Sources = a.sources
			for repo, n := range a.perRepo {
				if total := repoTotals[repo]; total > 0 {
					cu.Bytes += byRepo[repo] * int64(n) / int64(total)
				}
			}
		}
		out = append(out, cu)
	}
	return out
}

func protection(cfg *config.Config, silent map[string]bool) (list []Protection, protected, overdue, failing, partial int) {
	look := TakeLook(cfg, time.Now(), silent)
	for _, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		whole, each := look.Of(rs)
		p := Protection{
			SourceID: rs.ID, Name: rs.Name, Category: rs.Category,
			Priority: string(rs.Priority), Enabled: rs.Enabled, BytesTotal: whole.Good.BytesTotal, // the last may have failed
			Archived: rs.Archived, Scheduled: rs.Schedule != "", Copy: whole, Copies: each,
		}

		if rs.Enabled {
			switch {
			case p.LastOK && !p.Overdue && p.Partial:
				partial++
			case p.LastOK && !p.Overdue:
				protected++
			case !p.NeverRun && !p.LastOK:
				failing++
			}
			if p.Overdue {
				overdue++
			}
		}
		list = append(list, p)
	}
	return list, protected, overdue, failing, partial
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " min"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " h"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + " days"
	}
}
