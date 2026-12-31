package storage

import (
	"bytes"
	"cmp"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Sheet is the recovery sheet of one repository: a page that is enough to get
// everything in it back when this PC is gone, with Spareshelf or without.
//
// What opens the backups is kept on the PC they are backups of, and Windows
// ties it to that PC. When it is the PC that broke, they are all still there and
// nobody can read them. So the password has to be somewhere else from the first
// day, and with it where the backups are, which is as easily forgotten.
func Sheet(r config.Repo, password string, account restic.Account, pc string, at time.Time) []byte {
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\r\n", args...) }

	w("Spareshelf recovery sheet: %s", r.Name)
	w("")
	w("This page gets your backups back when this PC is lost or broken.")
	w("Print it, or keep it in a password manager: anywhere but only on this PC.")
	w("Whoever has it can read your backups. Without the password on it nobody")
	w("can, and nobody can give you a new one.")
	w("")
	w("Made on %s, on the PC %s.", at.Format("2 January 2006"), pc)
	w("")
	fields := sheetFields(r, account)
	if r.LentBy != "" { // who can be asked, when signing in stops working
		fields = append([]Part{{"Belongs to", fmt.Sprintf("%s, who gave you %s of it", r.LentBy, restic.Size(r.LimitBytes))}}, fields...)
	}
	fields = append(fields, Part{"Backup password", password})
	for _, f := range fields {
		w("%-17s %s", f.Label+":", f.Value)
	}
	if strings.HasPrefix(r.Folder(), `\\`) {
		w("")
		w("Windows asked for the user name and the sign-in password when this folder")
		w("was first opened. Spareshelf does not know them, so write them in, or leave")
		w("them empty if it never asked. On a new PC, open the folder in Explorer and")
		w("sign in there before anything else.")
	}
	w("")
	w("With Spareshelf, on any PC")
	if r.Folder() == "" && locate(r).host == "" {
		// An address of restic's own, or of an ssh nickname that only this PC
		// knows. There is no field to type either into.
		w("  This storage was written into Spareshelf's settings by hand, and Add")
		w("  storage cannot take it. A USB stick made under Keys can: it holds the")
		w("  settings, the keys and the passwords. Plug it in on the new PC before")
		w("  anything is backed up there, and Home offers to set the PC up from it.")
	} else {
		w("  1. Install Spareshelf, open it and choose Add storage.")
		w("  2. Choose %s and type in what is above.", kindWords(r))
		w("  3. Spareshelf finds the backups that are there and asks for the backup")
		w("     password. After that, everything in them is under Files.")
	}
	w("")
	w("Without Spareshelf")
	w("  The backups are ordinary restic ones, and restic is free: https://restic.net")
	w("  With it, in PowerShell:")
	w("")
	for _, line := range commands(r, password, account) {
		w("    %s", line)
	}
	w("")
	w("  That lists the backups and gets the newest one back. Every folder has")
	w("  backups of its own: for another, put its ID from the list in place of")
	w("  latest. The last line makes the files yours: they keep the permissions")
	w("  they had, and on another PC those are for an account it does not have.")
	return b.Bytes()
}

// Part is one of the things that say where storage is, by the name that the page
// for adding storage has for it.
type Part struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Parts are where storage is, one thing at a time. In one line, a user name could
// be made to look like the server, and the server be out of sight behind it.
func Parts(r config.Repo) []Part {
	if folder := r.Folder(); folder != "" {
		return []Part{{"Folder", folder}}
	}
	p := locate(r)
	switch {
	case p.host == "": // written by hand, in a way of restic's own
		return []Part{{"Address", r.URL}}
	case r.Backend == "s3":
		return []Part{{"Address", p.host}, {"Bucket", p.bucket}, {"Folder", p.folder}}
	}
	return []Part{{"Server", p.host}, {"Port", p.port}, {"User name", p.user}, {"Folder", p.folder}}
}

// sheetFields are what has to be typed to reach the storage from another PC, as
// the page for adding it asks for it.
func sheetFields(r config.Repo, account restic.Account) []Part {
	out := Parts(r)
	switch {
	case r.Folder() != "":
		if r.Drive != nil && r.Drive.Label != "" {
			out = append(out, Part{"On the drive", r.Drive.Label + " (its letter may be another one next time)"})
		}
		if strings.HasPrefix(r.Folder(), `\\`) {
			const blank = "______________________________"
			out = append(out, Part{"User name", blank}, Part{"Sign-in password", blank})
		}
	case locate(r).host == "":
	case r.Backend == "s3":
		out = append(out, Part{"Access key ID", account.Name}, Part{"Secret key", account.Secret})
		for _, o := range r.Options {
			if region, ok := strings.CutPrefix(o, "s3.region="); ok {
				out = append(out, Part{"Region", region})
			}
		}
	case r.Account == "":
		out = append(out, Part{"Signs in with", "a key that is only on this PC. On another one, Spareshelf makes " +
			"a new key, which then has to be added on the server."})
	default:
		out = append(out, Part{"Sign-in password", legible(account.Secret)})
	}
	return out
}

// legible is a password for reading off a page, where nobody sees a space at
// either end of it.
func legible(password string) string {
	var spaced []string
	if strings.HasPrefix(password, " ") {
		spaced = append(spaced, "begins")
	}
	if strings.HasSuffix(password, " ") {
		spaced = append(spaced, "ends")
	}
	if len(spaced) == 0 {
		return password
	}
	return password + "  (it " + strings.Join(spaced, " and ") + " with a space)"
}

// location is an address taken apart into what someone types in to make it.
type location struct{ host, port, user, bucket, folder string }

func locate(r config.Repo) location {
	u, err := url.Parse(strings.TrimPrefix(r.URL, "s3:"))
	if err != nil || u.Host == "" || r.Backend != "s3" && r.Backend != "sftp" {
		return location{}
	}
	p := location{host: u.Hostname(), port: cmp.Or(u.Port(), "22"), user: u.User.Username(),
		folder: strings.TrimPrefix(u.Path, "/")}
	if r.Backend == "s3" {
		p.host = strings.TrimPrefix(u.Scheme+"://"+u.Host, "https://")
		p.bucket, p.folder, _ = strings.Cut(p.folder, "/")
	}
	return p
}

// Place is where storage is, as someone who knows it would say it.
func Place(r config.Repo) string {
	if folder := r.Folder(); folder != "" {
		return folder
	}
	p := locate(r)
	switch {
	case p.host == "":
		return r.URL
	case r.Backend == "s3":
		return p.bucket + "/" + p.folder + " at " + p.host
	}
	at := p.folder + " on " + p.user + "@" + p.host
	if p.port != "22" {
		at += ", port " + p.port
	}
	return at
}

// Name is what storage could be called, going by where it is.
func Name(r config.Repo) string {
	p, folder := locate(r), r.Folder()
	server, shared := strings.CutPrefix(folder, `\\`)
	switch letter := filepath.VolumeName(folder); {
	case shared:
		server, _, _ = strings.Cut(server, `\`)
		return server
	case r.Drive != nil && r.Drive.Label != "":
		return r.Drive.Label
	case letter != "" && strings.EqualFold(letter, systemLetter()):
		return "This PC"
	case letter != "":
		return "Drive " + strings.ToUpper(letter[:1])
	case r.Backend == "s3" && p.bucket != "":
		return p.bucket
	case strings.HasSuffix(p.host, boxHost):
		return "Storage Box"
	case p.host != "":
		return p.host
	}
	return "Storage"
}

// kindWords is what the page for adding storage calls this kind of it.
func kindWords(r config.Repo) string {
	switch {
	case r.Folder() != "" && strings.HasPrefix(r.Folder(), `\\`):
		return "“NAS or shared folder”"
	case r.Folder() != "":
		return "“Drive or folder”"
	case r.Backend == "s3":
		return "“S3 storage”"
	// Under that name the page takes a password and nothing else. With a key, or
	// at another port, a box is a server like any other.
	case strings.HasSuffix(locate(r).host, boxHost) && locate(r).port == "22" && r.Account != "":
		return "“Hetzner Storage Box”"
	}
	return "“Server (SFTP)”"
}

// commands are what to type to see the backups and to get the newest one back,
// with nothing but restic.
func commands(r config.Repo, password string, account restic.Account) []string {
	out := []string{"$env:RESTIC_PASSWORD = " + psQuoted(password)}
	if r.Backend == "s3" {
		out = append(out, "$env:AWS_ACCESS_KEY_ID = "+psQuoted(account.Name),
			"$env:AWS_SECRET_ACCESS_KEY = "+psQuoted(account.Secret))
	}
	options := ""
	for _, o := range r.Options {
		// What Spareshelf tells ssh is about running with nobody there, and
		// about a key that is on this PC.
		if !strings.HasPrefix(o, "sftp.args=") {
			options += " -o " + psQuoted(o)
		}
	}
	// By then the drive may be one that takes no lock any more.
	at := " -r " + psQuoted(r.URL) + options + " --no-lock"
	return append(out, "restic"+at+" snapshots", `restic`+at+` restore latest --target C:\Restored`,
		// Spareshelf does this itself. See the restore package.
		`icacls C:\Restored /reset /T /C /Q`)
}

// psQuoted is a word as PowerShell takes it, whatever is in it. What is in it may
// come from an invitation, and somebody pastes the line.
func psQuoted(s string) string { return "'" + psQuotes.Replace(s) + "'" }

// PowerShell takes each of these for a quote, and two of them for one that does
// not end anything.
var psQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")
