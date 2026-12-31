// Command standin is what try.ps1 has the setup install in Spareshelf's place. It writes down how
// it was started and from where, and does nothing else.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	asked := strings.Join(os.Args[1:], " ")
	exe, _ := os.Executable()
	f, err := os.OpenFile(os.Getenv("TRIAL_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(9)
	}
	fmt.Fprintf(f, "RAN %s FROM %s\r\n", asked, filepath.Dir(exe))
	if f.Close() != nil {
		os.Exit(9)
	}
	if asked == "" {
		return
	}
	switch os.Getenv("TRIAL_REFUSED") {
	case asked:
		os.Exit(1)
	case asked + " without a word": // --quit, when nobody has answered
		os.Exit(2)
	}
}
