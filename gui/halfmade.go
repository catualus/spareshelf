package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// Storage that was begun, and that is not in the settings yet.
//
// Making it takes a few seconds, and over a slow line a minute. When the power goes in the
// middle of that, or the settings cannot be saved after it, there is storage somewhere that is
// on no list. Its password was on a page that is gone, and whoever tried again was told that
// there are backups already, and to type what is on their recovery sheet, which never was.
//
// So the password is on this PC before there is anything that it opens, and stays until the
// storage is in the settings.

// begunAs is what the password of new storage is kept as until then.
func begunAs(r config.Repo) string { return "begun-" + spaceID(storage.Whereabouts(r)) }

// begunWith is the password that this PC began storage with that is not in the settings, or "".
func begunWith(r config.Repo) (string, error) {
	store, err := secrets.DefaultStore()
	if err != nil {
		return "", err
	}
	password, err := store.Get(begunAs(r))
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrSealed) {
		return "", nil
	}
	return password, err
}

// forgetBegun is for storage that is in the settings, where its password is kept as well.
func forgetBegun(r config.Repo) {
	store, err := secrets.DefaultStore()
	if err == nil {
		err = store.Delete(begunAs(r))
	}
	if err != nil {
		log.Printf("storage: a password that is kept twice now could not be deleted: %v", err)
	}
}

// makeNew is a variable for the tests, most of which only need storage to be there.
var makeNew = func(ctx context.Context, d storage.Draft, bin, password string) (config.Repo, error) {
	return d.Make(ctx, bin, password, nil)
}

// makeStorage makes storage where a draft leads, with a password that is kept first.
func makeStorage(ctx context.Context, bin string, d storage.Draft, password string) (config.Repo, error) {
	r, err := d.Repo()
	if err != nil {
		return config.Repo{}, err
	}
	was, err := begunWith(r)
	if err != nil {
		return config.Repo{}, err
	}
	if was != password {
		if was != "" {
			switch in, err := d.Inside(ctx, bin, was); {
			case err != nil:
				return config.Repo{}, err
			case in != nil:
				return config.Repo{}, &storage.Problem{Msg: "Spareshelf has begun this storage already, with another password. " +
					"Check again, and it goes on with that one."}
			}
		}
		store, err := secrets.DefaultStore()
		if err == nil {
			err = store.Set(begunAs(r), password)
		}
		if err != nil {
			return config.Repo{}, err
		}
	}
	made, err := makeNew(ctx, d, bin, password)
	if _, begun := errors.AsType[*storage.UnfinishedError](err); err != nil && !begun && was != password {
		forgetBegun(r) // it opens nothing
	}
	return made, err
}

// storageMade waits until no storage is being made any more, for that long at most, and has
// none begun after that. Quitting in the middle of it would leave it half made.
func storageMade(limit time.Duration) bool {
	if addingStorage.TryLock() {
		return true
	}
	log.Print("quit: waiting for the storage that is being added")
	trayStatus.setQuitting()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); {
		if time.Sleep(200 * time.Millisecond); addingStorage.TryLock() {
			return true
		}
	}
	return false
}
