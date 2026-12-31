package coverage

import (
	"fmt"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/restic"
)

// Missed is what a backup did not get of what it was to store.
//
// It is said by name, on the run itself. The run is partial, which reads as fine at a
// glance, and "1 item could not be read" was all there was to find of it anywhere: a drive
// left unplugged for weeks looked like an open spreadsheet, and of a file that is in no
// backup at all nobody could find out which one it is.
type Missed struct {
	// Gone are the paths that were not there at all.
	Gone []string
	// What could not be read, by what kept it from being read. An open file is in the next
	// backup, and one on a disk that is breaking is in none any more: that was called open
	// as well.
	denied, inUse, broken unread
}

// unread is files that could not be read, all of them for the same kind of reason.
type unread struct {
	n     int
	names []string // the first few of them
	why   string   // what Windows said of the first
}

func (u *unread) add(item, why string) {
	if u.n++; u.n == 1 {
		u.why = why
	}
	if item != "" && len(u.names) < mostNamed && !slices.Contains(u.names, item) {
		u.names = append(u.names, item)
	}
}

// mostNamed is how many of a list a sentence names.
const mostNamed = 3

// Add takes in what restic said of one.
func (m *Missed) Add(e restic.ErrorEvent) {
	why := e.Message[strings.LastIndex(e.Message, ": ")+1:] // and not what was being done to which file
	why = strings.Trim(why, ". \n")
	switch {
	case e.Missing:
		m.Gone = append(m.Gone, e.Item)
	case restic.NotAllowed(e.Message):
		m.denied.add(e.Item, why)
	case restic.InUse(e.Message):
		m.inUse.add(e.Item, why)
	default:
		m.broken.add(e.Item, why)
	}
}

func (m Missed) unread() int { return m.denied.n + m.inUse.n + m.broken.n }

// Count is how many there were.
func (m Missed) Count() int { return len(m.Gone) + m.unread() }

// Say says which are not in the backup and why, or nothing where it got everything. followed
// is the links that it went through: a path that one of them led to is not on the folder's own
// list, and it goes on being missed until that link is gone.
func (m Missed) Say(followed []Link) string {
	var all []string
	if len(m.Gone) > 0 {
		all = append(all, m.gone(followed))
	}
	return strings.Join(append(all, m.reasons(true)...), "; ")
}

func (m Missed) gone(followed []Link) string {
	was, it := "was", "it is"
	if len(m.Gone) > 1 {
		was, it = "were", "they are"
	}
	out := fmt.Sprintf("%s %s not found, so %s NOT in this backup — plug the drive in, "+
		"or add the folder where it is now", firstOf(m.Gone, len(m.Gone)), was, it)
	for _, p := range m.Gone[:min(len(m.Gone), mostNamed)] {
		if i := slices.IndexFunc(followed, func(l Link) bool { return strings.EqualFold(l.Target, p) }); i >= 0 {
			out += fmt.Sprintf(". %s is a link to %s: if that is gone for good, delete the link", followed[i].Path, p)
		}
	}
	return out
}

// reasons says of each kind what could not be read, and what for. With end, that it is not in
// the backup as well.
func (m Missed) reasons(end bool) (all []string) {
	say := func(u unread, why func(them string) string) {
		what, them, so := firstOf(u.names, u.n), "it", "it is"
		switch {
		case u.n == 0:
			return
		case len(u.names) > 0:
		case u.n == 1:
			what = "1 item"
		default:
			what = fmt.Sprintf("%d items", u.n)
		}
		if u.n > 1 {
			them, so = "them", "they are"
		}
		what += " could not be read" + why(them)
		if end {
			what += ", so " + so + " NOT in this backup"
		}
		all = append(all, what)
	}
	say(m.broken, func(string) string {
		if m.broken.why == "" {
			return ""
		}
		return " (the reason given is “" + m.broken.why + "”)"
	})
	say(m.denied, func(them string) string { return ", because Windows does not let you read " + them })
	say(m.inUse, func(them string) string { return ", because another program has " + them + " open" })
	return all
}

// firstOf names the first few of a list, for a sentence. all is how many are in it.
func firstOf(names []string, all int) string {
	names = slices.Clone(names[:min(len(names), mostNamed)])
	if more := all - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	if last := len(names) - 1; last > 0 {
		return strings.Join(names[:last], ", ") + " and " + names[last]
	}
	return strings.Join(names, "")
}
