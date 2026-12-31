package vault

import (
	"bufio"
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RepoPassword is one of Spareshelf's own repository passwords, with what else it
// takes to reach the repository it opens.
type RepoPassword struct {
	Repo     string
	URL      string
	Options  []string
	Secret   string // the name Spareshelf stores it under
	Password string
	// Account and AccountSecret are what the storage itself asks for, before
	// restic gets as far as the password: the two halves of an S3 access key,
	// or the name and password of an account on an SFTP server.
	Account       string
	AccountSecret string
}

// FormatPasswords writes the passwords as a page a person can read: if the
// worst happens, this file and the restic.exe beside it are enough to reach
// every backup without Spareshelf at all.
func FormatPasswords(ps []RepoPassword, at time.Time, host string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Spareshelf repository passwords\r\n")
	fmt.Fprintf(&b, "Written %s on %s.\r\n", at.Format("2 Jan 2006, 15:04"), host)
	fmt.Fprintf(&b, "Each one opens a restic repository. Keep this secret.\r\n")
	if slices.ContainsFunc(ps, func(p RepoPassword) bool { return p.Account != "" }) {
		fmt.Fprintf(&b, "An account is what the storage asks for first: the user and password of a\r\n")
		fmt.Fprintf(&b, "server, or the ID and secret of an S3 access key.\r\n")
	}
	for _, p := range ps {
		fmt.Fprintf(&b, "\r\nRepository: %s\r\n", p.Repo)
		fmt.Fprintf(&b, "Address:    %s\r\n", p.URL)
		for _, o := range p.Options {
			fmt.Fprintf(&b, "Option:     %s\r\n", o)
		}
		if p.Account != "" {
			fmt.Fprintf(&b, "Account:    %s\r\n", p.Account)
			fmt.Fprintf(&b, "Its secret: %s\r\n", p.AccountSecret)
		}
		fmt.Fprintf(&b, "Stored as:  %s\r\n", p.Secret)
		fmt.Fprintf(&b, "Password:   %s\r\n", p.Password)
	}
	return b.Bytes()
}

// ParsePasswords reads FormatPasswords back.
func ParsePasswords(data []byte) ([]RepoPassword, error) {
	var out []RepoPassword
	var cur *RepoPassword
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		key, written, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val := strings.TrimSpace(written)
		if key == "Repository" {
			out = append(out, RepoPassword{Repo: val})
			cur = &out[len(out)-1]
			continue
		}
		if cur == nil {
			continue
		}
		switch key {
		case "Address":
			cur.URL = val
		case "Option":
			cur.Options = append(cur.Options, val)
		case "Account":
			cur.Account = val
		case "Its secret":
			// Not trimmed: a space at the end of a server's password is part of it.
			cur.AccountSecret = strings.TrimPrefix(written, " ")
		case "Stored as":
			cur.Secret = val
		case "Password":
			cur.Password = val
		}
	}
	for _, p := range out {
		if p.Secret == "" || p.Password == "" {
			return nil, fmt.Errorf("the passwords file is incomplete for “%s”", p.Repo)
		}
	}
	return out, sc.Err()
}
