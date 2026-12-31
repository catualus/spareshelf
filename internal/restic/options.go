package restic

import (
	"errors"
	"strings"
	"unicode"
)

// Words splits a command as restic splits rclone.program, sftp.command and
// their args: at spaces, except inside single or double quotes, which are
// dropped.
//
// It follows restic's own splitter to the letter, oddities included, because
// what Spareshelf reads out of such a command has to be what restic runs: a
// backslash outside quotes separates words like a space does, one inside them
// is kept, and a quote straight after a backslash is an ordinary character.
// A Windows path with a space in it is therefore written in quotes and with
// forward slashes. Measured against restic 0.20.0; see TestWordsAgreesWithRestic.
func Words(command string) ([]string, error) {
	var (
		words []string
		quote rune
		last  rune
		start = -1
	)
	splits := func(c rune) bool {
		if last != '\\' {
			switch {
			case quote != 0 && c == quote:
				quote = 0
				return true
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
				return true
			}
		}
		last = c
		return quote == 0 && (c == '\\' || unicode.IsSpace(c))
	}
	for i, c := range command {
		switch {
		case splits(c):
			if start >= 0 {
				words = append(words, command[start:i])
				start = -1
			}
		case start < 0:
			start = i
		}
	}
	if start >= 0 {
		words = append(words, command[start:])
	}
	if quote != 0 {
		return nil, errors.New("a quote in it is never closed")
	}
	if len(words) == 0 {
		return nil, errors.New("it is empty")
	}
	return words, nil
}

// Quoted is a path as one word of such a command.
func Quoted(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	if strings.ContainsFunc(path, func(c rune) bool { return unicode.IsSpace(c) || c == '\'' }) {
		return `"` + path + `"`
	}
	return path
}

// optionArg is a setting the way restic's -o takes it.
//
// Each -o is read as a line of CSV. One with a comma in it was two settings,
// and one with a quote further along was refused outright, "bare \" in
// non-quoted-field", which is what a key in the folder of someone called
// "Ann Smith" comes to: every backup failed on the way Spareshelf itself had
// written the path. One that begins with a quote was written as CSV already.
func optionArg(o string) string {
	if strings.HasPrefix(o, `"`) || !strings.ContainsAny(o, "\",\r\n") {
		return o
	}
	return `"` + strings.ReplaceAll(o, `"`, `""`) + `"`
}
