//go:build windows

package power

import (
	"os/exec"
	"strings"
	"testing"
)

// powercfg /requests lists live power requests by their reason, which is the
// only outside view of whether one actually took. It needs elevation on some
// machines, so a refusal skips rather than fails.
func TestRequestIsVisibleToWindows(t *testing.T) {
	release := Hold("power package test")
	defer release()
	out, err := exec.Command("powercfg", "/requests").CombinedOutput()
	if err != nil {
		t.Skipf("powercfg /requests unavailable: %v", err)
	}
	if !strings.Contains(string(out), "Spareshelf: power package test") {
		t.Fatalf("the request is not listed by powercfg:\n%s", out)
	}
}

func TestAcquireTakesARequest(t *testing.T) {
	release := acquire("acquire test")
	if release == nil {
		t.Fatal("PowerCreateRequest/PowerSetRequest failed")
	}
	release()
}
