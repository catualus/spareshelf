package winresource

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// The built executable must carry a readable version resource.
//
// This is here because it did not, for the entire life of the build script,
// under a comment saying it did. `wails3 generate syso` accepts an -info file
// and writes the strings into the .syso without a matching RT_VERSION entry in
// the resource directory: the bytes are in the binary, so grepping for
// "CompanyName" finds it and everything looks fine, while Windows reports
// "resource type not found" and the Properties panel is blank.
//
// Nothing else would notice. The application runs, the icon appears, and the
// only symptom is an empty panel nobody opens — which is why this asks the same
// Win32 API Explorer uses rather than checking the file for strings.
func TestBuiltExecutableHasReadableVersionInfo(t *testing.T) {
	exe := findExe(t)
	if exe == "" {
		t.Skip("no built executable; run build.ps1 first")
	}

	size, err := windows.GetFileVersionInfoSize(exe, nil)
	if err != nil || size == 0 {
		t.Fatalf("%s has no readable version resource (size=%d, err=%v)\n"+
			"The .syso is probably missing its RT_VERSION entry — see build.ps1.", exe, size, err)
	}

	buf := make([]byte, size)
	if err := windows.GetFileVersionInfo(exe, 0, size, unsafePtr(buf)); err != nil {
		t.Fatalf("GetFileVersionInfo: %v", err)
	}

	var fixed *windows.VS_FIXEDFILEINFO
	var l uint32
	if err := windows.VerQueryValue(unsafePtr(buf), `\`, unsafePtr2(&fixed), &l); err != nil {
		t.Fatalf("VerQueryValue: %v", err)
	}
	if fixed.FileVersionMS == 0 && fixed.FileVersionLS == 0 {
		t.Error("the file version is 0.0.0.0")
	}
	t.Logf("%s reports %d.%d.%d.%d", filepath.Base(exe),
		fixed.FileVersionMS>>16, fixed.FileVersionMS&0xffff,
		fixed.FileVersionLS>>16, fixed.FileVersionLS&0xffff)
}

// findExe prefers the installed copy, falling back to the build output.
func findExe(t *testing.T) string {
	t.Helper()
	candidates := []string{}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		candidates = append(candidates, filepath.Join(local, "Programs", "Spareshelf", "Spareshelf.exe"))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "..", "..", "gui", "bin", "Spareshelf.exe"))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}
