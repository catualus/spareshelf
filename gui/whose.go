package main

import (
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// Storage with backups in it has those of some PC: this one, from before, one whose place it
// takes, or one that is still in use. The name that they are stored under tells them apart,
// and two PCs can go by the same one, as can two people who have an account on one. Another's
// that are taken for this PC's count as copies of its folders, and are deleted along with
// them. So whoever adds such storage says which it is, before anything is added.

// StoredPC is a PC that has backups in storage which is being added.
type StoredPC struct {
	Name    string    `json:"name"`
	At      time.Time `json:"at"`      // when it last stored something there
	Folders []string  `json:"folders"` // what of
	// SameName is this PC being called that as well, and Account the folders being of
	// somebody else who has an account on it.
	SameName bool `json:"sameName,omitempty"`
	Account  bool `json:"account,omitempty"`

	paths []string // where those folders were
}

// WhichPC is what there is to ask about them.
type WhichPC struct {
	PCs []StoredPC `json:"pcs"`
	// Apart is the name that this PC's backups get there if it is none of them.
	Apart string `json:"apart"`
	// Likely is the answer to begin with, or "" where nothing says which.
	Likely string `json:"likely,omitempty"`
}

// The answers to it: noneOfThem, or onePC and the name of the one whose backups are this
// PC's from now on.
const (
	noneOfThem = "none"
	onePC      = "pc:"
)

// nameThere is the name that this PC stores its backups under in storage which has these in
// it, or "" for the one that it goes by everywhere. which is what was answered, "" while
// nobody has been asked, and ask is what to ask them where there is no telling.
func nameThere(cfg *config.Config, stored []restic.Snapshot, which string) (name string, ask *WhichPC) {
	pcs := storedBy(cfg, stored)
	if len(pcs) == 0 {
		return "", nil
	}
	names := make([]string, len(pcs))
	for i, p := range pcs {
		names[i] = p.Name
	}
	ask = &WhichPC{PCs: pcs, Apart: cfg.Apart(names), Likely: likeliest(cfg, pcs)}
	one, isOne := strings.CutPrefix(which, onePC)
	switch {
	case which == noneOfThem:
		name = ask.Apart
	case isOne && slices.Contains(names, one):
		name = one
	default:
		if name = storedAs(stored); name == "" {
			return "", ask
		}
	}
	if strings.EqualFold(name, cfg.PC) {
		name = ""
	}
	return name, nil
}

// storedBy is the PCs whose folders are in there, the one that stored something last first.
// What was not made by Spareshelf is nobody's, and nothing here deletes it.
func storedBy(cfg *config.Config, stored []restic.Snapshot) []StoredPC {
	stored = slices.Clone(stored)
	slices.SortStableFunc(stored, func(a, b restic.Snapshot) int { return b.Time.Compare(a.Time) })
	var out []StoredPC
	seen := map[string]bool{}
	// Old recordings are archived from below their folder, whose own backups have its name.
	for _, want := range []string{"source", "aged"} {
		for _, s := range stored {
			kind, id, _ := classifySnapshot(s.Tags)
			if kind != want || s.Hostname == "" {
				continue
			}
			i := slices.IndexFunc(out, func(p StoredPC) bool { return strings.EqualFold(p.Name, s.Hostname) })
			if i < 0 {
				i = len(out)
				out = append(out, StoredPC{Name: s.Hostname})
			}
			p := &out[i]
			if s.Time.After(p.At) {
				p.At = s.Time
			}
			if key := strings.ToLower(s.Hostname) + "/" + id; !seen[key] {
				seen[key] = true
				p.Folders = append(p.Folders, firstBase(s.Paths, id))
				p.paths = append(p.paths, s.Paths...)
			}
		}
	}
	for i := range out {
		p := &out[i]
		slices.SortFunc(p.Folders, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		computer, _, _ := strings.Cut(p.Name, " (") // the rest is whose account it was, see config.NewPC
		here := strings.EqualFold(computer, config.ThisPC())
		p.SameName = here || strings.EqualFold(p.Name, cfg.PC)
		p.Account = here && config.OthersHere(p.paths)
	}
	slices.SortStableFunc(out, func(a, b StoredPC) int { return b.At.Compare(a.At) })
	return out
}

// likeliest is the answer to begin with. A PC that goes by this one's name is most likely this
// one, as is one with this computer's name and folders of this user. Nothing is likely about
// any other: it can have been replaced, or be the one in the next room.
func likeliest(cfg *config.Config, pcs []StoredPC) string {
	home, _ := os.UserHomeDir()
	for _, sure := range []func(p StoredPC) bool{
		func(p StoredPC) bool { return strings.EqualFold(p.Name, cfg.PC) },
		func(p StoredPC) bool {
			return p.SameName && slices.ContainsFunc(p.paths, func(at string) bool { return config.Covers(home, at) })
		},
	} {
		if i := slices.IndexFunc(pcs, func(p StoredPC) bool { return !p.Account && sure(p) }); i >= 0 {
			return onePC + pcs[i].Name
		}
	}
	if !slices.ContainsFunc(pcs, func(p StoredPC) bool { return !p.Account }) {
		return noneOfThem
	}
	return ""
}

// storedAs is the name that the newest of these has which this PC itself made, or "" where
// its history knows none of them. Storage that was removed and is added again needs no
// question.
func storedAs(stored []restic.Snapshot) string {
	logf, err := history.Default()
	if err != nil {
		return ""
	}
	made, err := logf.Made()
	if err != nil {
		log.Printf("storage: whether this PC made any of the backups there: %v", err)
		return ""
	}
	var last restic.Snapshot
	for _, s := range stored {
		if _, ok := made[s.ID]; ok && s.Time.After(last.Time) {
			last = s
		}
	}
	return last.Hostname
}
