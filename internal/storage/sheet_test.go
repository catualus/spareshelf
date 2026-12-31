package storage

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// The lines for PowerShell are pasted by somebody who has lost their PC, and what
// is in them may have come from an invitation. Whatever that is, it is one word.
func TestNoCommandGetsOntoTheSheet(t *testing.T) {
	const evil = "\u2019;calc;\u2019"
	r := config.Repo{Name: "Cat's", URL: "s3:https://s3.example.com/theirs/spareshelf" + evil, Backend: "s3", Account: "KEY" + evil,
		Options: []string{"s3.region=x" + evil}}
	sheet := string(Sheet(r, "password"+evil, restic.Account{Name: r.Account, Secret: "secret" + evil}, "pc", time.Now()))
	for _, word := range []string{r.URL, r.Account, r.Options[0], "password" + evil, "secret" + evil} {
		if !strings.Contains(sheet, " "+psQuoted(word)) {
			t.Errorf("%q is not in quotes:\n%s", word, sheet)
		}
	}

	shell, err := exec.LookPath("pwsh")
	if err != nil {
		if shell, err = exec.LookPath("powershell"); err != nil {
			t.Skip("no PowerShell here")
		}
	}
	var lines, want []string
	for _, quote := range []string{"'", "\u2018", "\u2019", "\u201a", "\u201b", `"`, "\u201c", "`", "''", "\u2019'"} {
		word := "a" + quote + ";Write-Output OUT;" + quote + "$(1+1)"
		// In numbers: what comes out of PowerShell is in one of several alphabets.
		lines = append(lines, "([int[]][char[]]"+psQuoted(word)+") -join ','")
		var numbers []string
		for _, c := range word {
			numbers = append(numbers, strconv.Itoa(int(c)))
		}
		want = append(want, strings.Join(numbers, ","))
	}
	out, err := exec.CommandContext(t.Context(), shell, "-NoProfile", "-NonInteractive", "-Command", strings.Join(lines, ";")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(out)); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("PowerShell takes them for\n%s\nand they are\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What a NAS wants to know before it opens a folder, only the Windows of the lost PC knew.
func TestTheSheetOfANAS(t *testing.T) {
	of := func(url string) string {
		return string(Sheet(config.Repo{Name: "Home", URL: url, Backend: "local"}, "x", restic.Account{}, "pc", time.Now()))
	}
	for _, url := range []string{`\\nas\backups`, "//nas/backups"} {
		if page := of(url); !strings.Contains(page, "User name:") || !strings.Contains(page, "Sign-in password:") ||
			!strings.Contains(page, "write them in") {
			t.Errorf("the sheet of %s does not ask for the sign-in:\n%s", url, page)
		}
	}
	if page := of(`E:\Backups`); strings.Contains(page, "User name") || strings.Contains(page, "sign") {
		t.Errorf("a drive needs no sign-in:\n%s", page)
	}
}

// Where an invitation leads is shown one thing at a time, by the names the page has.
func TestWhereStorageIsInParts(t *testing.T) {
	for url, want := range map[string]string{
		"sftp://ann@nas.local:22/spareshelf":       "Server=nas.local, Port=22, User name=ann, Folder=spareshelf",
		"sftp://ann%40a.example@b.example:2222//x": "Server=b.example, Port=2222, User name=ann@a.example, Folder=/x",
		"s3:https://s3.example.com/mine/pc/one":    "Address=s3.example.com, Bucket=mine, Folder=pc/one",
		"s3:http://127.0.0.1:9000/mine/pc":         "Address=http://127.0.0.1:9000, Bucket=mine, Folder=pc",
		`E:\Backups`:                               `Folder=E:\Backups`,
		"rclone:there":                             "Address=rclone:there",
	} {
		var got []string
		for _, p := range Parts(config.Repo{URL: url, Backend: config.BackendOf(url)}) {
			got = append(got, p.Label+"="+p.Value)
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %s, want %s", url, strings.Join(got, ", "), want)
		}
	}
}
