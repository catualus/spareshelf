// Package gaming says whether a game is running, so bulk transfers can wait
// for it. It asks Steam, which records the game it has running.
package gaming

import (
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// steamKey is where Steam keeps what it says about itself, under the user's
// own part of the registry.
const steamKey = `Software\Valve\Steam`

// s&box and the editor its games are made in. Steam lists the editor as an app
// of its own, but it runs under the game's number, so that number does not say
// which of the two is open. The editor is a tool, open for hours at a time, and
// for as long as it was, nothing was verified or cleaned up.
const (
	sbox       = 590830
	sboxEditor = 2129370
)

// RunningAppID returns the app ID of the game Steam currently has running, or 0
// for none.
//
// Steam maintains this value itself, which makes it a far better signal than
// guessing from process names: it is set for every game regardless of what the
// executable is called, it clears when the game exits or crashes, and reading it
// costs a registry lookup rather than a walk of every process on the machine.
//
// A game being open blocks nothing, but it is the moment when spending the
// uplink on a bulk backup costs the user ping, which is what
// ThrottleWhileGaming is about.
func RunningAppID() (uint32, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, steamKey, registry.QUERY_VALUE)
	if err != nil {
		// Steam not installed for this user is not an error worth propagating
		// into a scheduler decision; it simply means no game is running.
		if err == registry.ErrNotExist {
			return 0, nil
		}
		return 0, err
	}
	defer k.Close()

	v, _, err := k.GetIntegerValue("RunningAppID")
	if err != nil {
		if err == registry.ErrNotExist {
			return 0, nil
		}
		return 0, err
	}
	return uint32(v), nil
}

// GameRunning reports whether a Steam game is currently running.
func GameRunning() bool {
	id, err := RunningAppID()
	if err != nil || id == 0 {
		return false
	}
	// That is one number, and a game can have been started beside the editor.
	return anyGame(append(runningApps(steamKey), id), openPrograms())
}

// anyGame reports whether any of the apps Steam has running is a game rather
// than the s&box editor, given the programs that are open. Without a sign of
// the editor, s&box counts as the game: a pause too many is shown at the foot
// of the window, and one too few is only noticed as lag.
func anyGame(apps []uint32, open map[string]bool) bool {
	return slices.ContainsFunc(apps, func(id uint32) bool {
		switch id {
		case sboxEditor:
			return false
		case sbox:
			return open["sbox.exe"] || !open["sbox-dev.exe"]
		}
		return true
	})
}

// runningApps is every app that Steam, at key, has marked as running.
func runningApps(key string) []uint32 {
	apps, err := registry.OpenKey(registry.CURRENT_USER, key+`\Apps`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer apps.Close()
	names, err := apps.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}
	var ids []uint32
	for _, name := range names {
		id, err := strconv.ParseUint(name, 10, 32)
		if err != nil {
			continue
		}
		app, err := registry.OpenKey(apps, name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		if running, _, err := app.GetIntegerValue("Running"); err == nil && running != 0 {
			ids = append(ids, uint32(id))
		}
		app.Close()
	}
	return ids
}

// openPrograms is the file name of every program that is running, in lower
// case, or nothing if Windows will not say.
func openPrograms() map[string]bool {
	list, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(list)
	open := map[string]bool{}
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(list, &p); err == nil; err = windows.Process32Next(list, &p) {
		open[strings.ToLower(windows.UTF16ToString(p.ExeFile[:]))] = true
	}
	return open
}
