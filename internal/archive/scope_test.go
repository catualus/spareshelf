package archive

import "testing"

func TestWithin(t *testing.T) {
	roots := []string{`C:\Users\me\Documents`, `D:\`}
	for p, want := range map[string]bool{
		`C:\Users\me\Documents`:         true,
		`c:\users\ME\documents\a\b.txt`: true,
		`C:\Users\me\Documents2\x`:      false,
		`C:\Users\me`:                   false,
		`E:\Code\x`:                     false,
		`D:\anything`:                   true,
	} {
		if got := within(p, roots); got != want {
			t.Errorf("within(%s) = %v, want %v", p, got, want)
		}
	}
}
