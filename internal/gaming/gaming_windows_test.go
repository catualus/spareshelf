package gaming

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// Steam lists the s&box editor as a game. It is a tool that people work in for
// hours, and must not hold up checks and cleanups.
func TestTheEditorIsNotAGame(t *testing.T) {
	const rocketLeague = 252950
	for _, c := range []struct {
		name string
		apps []uint32
		open []string
		want bool
	}{
		{"nothing", nil, []string{"steam.exe"}, false},
		{"a game", []uint32{rocketLeague}, []string{"rocketleague.exe"}, true},
		{"the editor", []uint32{sbox}, []string{"sbox-dev.exe"}, false},
		{"the editor by its own number", []uint32{sboxEditor}, []string{"sbox-dev.exe"}, false},
		{"both of its numbers", []uint32{sbox, sboxEditor}, []string{"sbox-dev.exe"}, false},
		{"the editor and its launcher", []uint32{sbox}, []string{"sbox-dev.exe", "sbox-launcher.exe"}, false},
		{"s&box itself", []uint32{sbox}, []string{"sbox.exe"}, true},
		{"s&box itself beside the editor", []uint32{sbox}, []string{"sbox-dev.exe", "sbox.exe"}, true},
		{"another game beside the editor", []uint32{sbox, rocketLeague}, []string{"sbox-dev.exe"}, true},
		{"another game beside the editor by its own number", []uint32{sboxEditor, rocketLeague}, []string{"sbox-dev.exe"}, true},
		{"s&box, and nothing says which", []uint32{sbox}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			open := map[string]bool{}
			for _, exe := range c.open {
				open[exe] = true
			}
			if got := anyGame(c.apps, open); got != c.want {
				t.Errorf("a game is running: %v, want %v", got, c.want)
			}
		})
	}
}

// Steam's own list is what tells a game started beside the editor.
func TestEveryAppSteamMarksAsRunningIsFound(t *testing.T) {
	key := `Software\Spareshelf test ` + strconv.Itoa(os.Getpid())
	apps := []string{"590830", "252950", "730", "620", "not a number"}
	t.Cleanup(func() {
		for _, name := range apps {
			registry.DeleteKey(registry.CURRENT_USER, key+`\Apps\`+name)
		}
		registry.DeleteKey(registry.CURRENT_USER, key+`\Apps`)
		registry.DeleteKey(registry.CURRENT_USER, key)
	})
	// Steam has said nothing about 620 yet.
	running := map[string]uint32{"590830": 1, "252950": 1, "730": 0, "not a number": 1}
	for _, name := range apps {
		k, _, err := registry.CreateKey(registry.CURRENT_USER, key+`\Apps\`+name, registry.SET_VALUE)
		if err != nil {
			t.Fatal(err)
		}
		if on, said := running[name]; said {
			if err := k.SetDWordValue("Running", on); err != nil {
				t.Fatal(err)
			}
		}
		k.Close()
	}

	got := runningApps(key)
	slices.Sort(got)
	if want := []uint32{252950, 590830}; !slices.Equal(got, want) {
		t.Errorf("running are %v, want %v", got, want)
	}
	if got := runningApps(key + " that is not there"); got != nil {
		t.Errorf("without Steam, running are %v", got)
	}
}

func TestOpenProgramsAreListedByFileName(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	open := openPrograms()
	if name := strings.ToLower(filepath.Base(self)); !open[name] {
		t.Errorf("%s, which is this test, is not among the %d programs found", name, len(open))
	}
	if open["no-such-program.exe"] {
		t.Error("a program that is not running was found")
	}
}
