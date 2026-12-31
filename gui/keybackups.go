package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Deleting just the backups of a folder that have a key in them.
//
// A key gets into a folder at some time, and leaves its backups again once Spareshelf knows that
// it is one. The button beside the warning used to delete all backups of the folder, those from
// before and after as well. The storage knows which ones have it.

// PreviewKeyDelete is PreviewRemoteDelete for only those of a folder's backups in one storage
// that have a key in them, by the key's ID on the Keys page.
func (a *App) PreviewKeyDelete(ctx context.Context, itemID, sourceID, repoName string) DeletePreview {
	p := DeletePreview{Kind: "source", ID: sourceID, Repo: repoName}
	cfg, err := a.cfg()
	if err != nil {
		p.Error = err.Error()
		return p
	}
	var it config.KeyItem
	known := false
	if cfg.Keys != nil {
		it, known = cfg.Keys.Item(itemID)
	}
	if !known {
		p.Error = "Spareshelf doesn't look after that key any more."
		return p
	}
	upTo, ok := heldUpTo(it)
	if !ok {
		p.Error = it.Name + " may be in backups as it is now."
		return p
	}
	unread, later, laterIn := 0, 0, ""
	p = a.previewDelete(ctx, cfg, "source", sourceID, repoName, func(ctx context.Context, repo *restic.Repo, snaps []restic.Snapshot) ([]restic.Snapshot, string, error) {
		// What was archived later, or for its age, is backups of the folder as well, and the
		// warning counts it.
		apart, err := repo.Snapshots(ctx)
		if err != nil {
			return nil, "", err
		}
		apart = slices.DeleteFunc(apart, func(s restic.Snapshot) bool {
			kind, id, _ := classifySnapshot(s.Tags)
			return !isApart(kind) || id != sourceID || madeBy(cfg, repoName, s) != ""
		})
		if len(snaps)+len(apart) == 0 {
			return nil, "This PC has stored nothing for it in " + repoName + ".", nil
		}
		asked := slices.DeleteFunc(slices.Concat(snaps, apart), func(s restic.Snapshot) bool {
			// One from after a key got its password has it with that. One that is on USB only is
			// not to be in any.
			return s.Empty() || !it.USBOnly && s.Time.After(upTo)
		})
		have, unsaid, err := withKey(ctx, cfg, repo, it, asked)
		if err != nil {
			return nil, "", err
		}
		// The warning goes by the days they were made on, and knows better from now on.
		noteWithout(it, asked, slices.Concat(have, unsaid))
		inApart := func(s restic.Snapshot) bool {
			return slices.ContainsFunc(apart, func(a restic.Snapshot) bool { return a.ID == s.ID })
		}
		if i := slices.IndexFunc(have, inApart); i >= 0 {
			laterIn = groupSnapshots(cfg, repoName, have[i:i+1])[0].Name
		}
		all := len(have)
		have = slices.DeleteFunc(have, inApart)
		later, unread = all-len(have), len(unsaid)
		if len(have) > 0 {
			return have, "", nil
		}
		none := fmt.Sprintf("No backup of it in “%s” has %s in it, so the warning goes.", repoName, it.Name)
		if later > 0 || unread > 0 {
			none = ""
		}
		if later > 0 {
			none = fmt.Sprintf("%s in “%s” %s %s in %s. To delete %s, open “%s” in Files.", count(later, "backup", "backups"), repoName,
				plural(later, "has", "have"), it.Name, plural(later, "it", "them"), plural(later, "that", "those"), laterIn)
		}
		if unread > 0 {
			none = strings.TrimSpace(none + " " + notRead(repoName, it.Name, unread))
		}
		return nil, none, nil
	})
	if p.Count > 0 {
		p.Later, p.LaterIn = later, laterIn
		if unread > 0 {
			p.Unread = notRead(repoName, it.Name, unread)
		}
	}
	return p
}

// notRead is said of backups of which the storage could not say whether they have a key in them.
func notRead(repoName, key string, n int) string {
	return fmt.Sprintf("Whether %s is in %s could not be looked up, because some of what is stored in “%s” is damaged. Check and repair that in Settings, and then look again.",
		key, count(n, "other backup", "other backups"), repoName)
}

// heldUpTo is until when backups can have a key in them in a form that they should not: at all,
// for one that is on USB only, or without its password. ok is false for any other.
func heldUpTo(it config.KeyItem) (at time.Time, ok bool) {
	switch {
	case it.USBOnly:
		return it.MarkedAt(), true
	case it.IsPolicy():
		return protectedSince(it)
	}
	return time.Time{}, false
}

// withKey is which of a folder's backups have a key in them, and of which that is not known. It
// asks the storage.
func withKey(ctx context.Context, cfg *config.Config, repo *restic.Repo, it config.KeyItem, snaps []restic.Snapshot) (have, unsaid []restic.Snapshot, err error) {
	final := restic.FinalPath(it.Path)
	var ids, at []string
	var roots []string
	for _, s := range snaps {
		ids = append(ids, s.ID)
		for _, root := range s.Paths {
			if slices.Contains(roots, root) {
				continue
			}
			roots = append(roots, root)
			for _, p := range keyIn(cfg, root, it.Path, final) {
				if !slices.Contains(at, p) {
					at = append(at, p)
				}
			}
		}
	}
	has, unread, err := repo.Holding(ctx, ids, at)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range snaps {
		if has[s.ID] {
			have = append(have, s)
		} else if unread[s.ID] {
			unsaid = append(unsaid, s)
		}
	}
	return have, unsaid, nil
}

// keyIn is where a key would be in a backup of root, in the form that the backup has. final is
// what Windows really names the key's path, as in holdsKey, whose answer this has to agree with.
func keyIn(cfg *config.Config, root, key, final string) (at []string) {
	look := func(folder, key string) {
		switch {
		case config.Covers(key, folder): // all of it is the key's
			at = append(at, restic.TreePath(root))
		case config.Covers(folder, key):
			if rel, err := filepath.Rel(folder, key); err == nil {
				at = append(at, path.Join(restic.TreePath(root), filepath.ToSlash(rel)))
			}
		}
	}
	folder := placeOf(cfg, root)
	look(folder, key)
	if !restic.OnNetwork(folder) {
		look(restic.FinalPath(folder), final)
	}
	return at
}

// ------------------------------------------------------- what is known already

// keylessFile is which backups turned out not to have a key in them. The warning on the Keys
// page goes by when a backup was made, since asking the storage each time would take too long,
// so it counts some that never had it. A backup doesn't change, so an answer is good for ever.
// Without the file it is only asked again.
const keylessFile = "without-key.json"

var keylessMu sync.Mutex

// keyless is that, by where the key is on this PC.
type keyless map[string][]string

func keylessPath() (string, error) {
	dir, err := catalog.CacheDir()
	return filepath.Join(dir, keylessFile), err
}

func readKeyless() keyless {
	k := keyless{}
	at, err := keylessPath()
	if err != nil {
		return k
	}
	b, err := os.ReadFile(at)
	if err != nil {
		return k
	}
	if err := json.Unmarshal(b, &k); err != nil || k == nil {
		return keyless{}
	}
	return k
}

// of reports whether a backup is known not to have the key in it. The history can have its ID
// shortened.
func (k keyless) of(it config.KeyItem, id string) bool {
	return len(id) >= 8 && slices.ContainsFunc(k[strings.ToLower(it.Path)], func(has string) bool { return strings.HasPrefix(has, id) })
}

// noteWithout keeps which of the backups that were asked about don't have the key.
func noteWithout(it config.KeyItem, asked, have []restic.Snapshot) {
	keylessMu.Lock()
	defer keylessMu.Unlock()
	k, key := readKeyless(), strings.ToLower(it.Path)
	was := len(k[key])
	for _, s := range asked {
		if !slices.ContainsFunc(have, func(h restic.Snapshot) bool { return h.ID == s.ID }) && !slices.Contains(k[key], s.ID) {
			k[key] = append(k[key], s.ID)
		}
	}
	if len(k[key]) == was {
		return
	}
	if err := writeKeyless(k); err != nil {
		log.Printf("keys: could not keep which backups are without %s: %v", it.Name, err)
	}
	invalidateViews()
}

func writeKeyless(k keyless) error {
	at, err := keylessPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(k)
	if err != nil {
		return err
	}
	if err := os.WriteFile(at+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(at+".tmp", at)
}

// lastBeside is lastCopy where some of the backups of a thing stay in the storage that the
// others are deleted from. Those can have all of it as well.
func lastBeside(ctx context.Context, cfg *config.Config, g *filesGroup, repoName string, going, staying []restic.Snapshot, others []string) (last, unsure bool, why string, elsewhere []string) {
	lacking := ""
	if len(staying) > 0 {
		if lacking = lacks(g.Kind, archiveOf(cfg, g, repoName), going, staying); lacking == "" {
			return false, false, "", nil
		}
	}
	last, unsure, why, elsewhere = lastCopy(ctx, cfg, g, going, others)
	if last && lacking != "" {
		return true, true, strings.TrimSuffix(why, onlyThisCopy) + ". What stays there " + lacking, nil
	}
	return last, unsure, why, elsewhere
}
