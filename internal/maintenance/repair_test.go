package maintenance

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/restic"
)

// Whatever becomes of what is done in it, the storage takes no deletion after that.
func TestStorageIsLockedAgainAfterARepair(t *testing.T) {
	repo := testRepo(t)
	oops := errors.New("oops")
	for what, do := range map[string]func(cancel func()) error{
		"goes well":    func(func()) error { return nil },
		"fails":        func(func()) error { return oops },
		"is cancelled": func(cancel func()) error { cancel(); return context.Canceled },
	} {
		box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
		w := leasedWindow(t, box)
		ctx, cancel := context.WithCancel(t.Context())
		var said []Phase
		open := false
		var want error
		err := During(ctx, repo, w, PhaseTakingOut, func(p Phase) { said = append(said, p) }, func(ctx context.Context) error {
			open, _ = w.IsOpen(ctx)
			want = do(cancel)
			return want
		})
		cancel()
		if !errors.Is(err, want) || !open {
			t.Errorf("%s: %v, and it was open: %v", what, err, open)
		}
		if box.files[authorizedKeys] != sample {
			t.Errorf("%s: it can still be deleted from", what)
		}
		if !slices.Equal(said, []Phase{PhaseUnlocking, PhaseOpening, PhaseTakingOut, PhaseClosing}) {
			t.Errorf("%s: it said %q", what, said)
		}
	}
}

// Somebody has to know when that did not work.
func TestStorageThatCouldNotBeLockedAgain(t *testing.T) {
	repo := testRepo(t)
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := leasedWindow(t, box)
	err := During(t.Context(), repo, w, PhaseTakingOut, func(Phase) {}, func(context.Context) error {
		box.files = map[string]string{} // it is not answering any more
		return errors.New("no more room")
	})
	if err == nil || !strings.Contains(restic.Explain(err.Error()), "could not be locked again") || !strings.Contains(err.Error(), "no more room") {
		t.Errorf("%v", err)
	}
}

func TestNothingIsDoneInStorageThatCannotBeOpened(t *testing.T) {
	repo := testRepo(t)
	nothing := func(context.Context) error { t.Error("it was done all the same"); return nil }
	if err := During(t.Context(), repo, Window{}, PhaseTakingOut, func(Phase) {}, nothing); err == nil {
		t.Error("without a way to open it")
	}
	w := leasedWindow(t, &fakeBox{files: map[string]string{}})
	if err := During(t.Context(), repo, w, PhaseTakingOut, func(Phase) {}, nothing); err == nil {
		t.Error("with nobody answering")
	}
	did := false
	if err := During(t.Context(), repo, Window{Direct: true}, PhaseTakingOut, func(Phase) {}, func(context.Context) error { did = true; return nil }); err != nil || !did {
		t.Errorf("where nothing has to be opened: %v, %v", did, err)
	}
}
