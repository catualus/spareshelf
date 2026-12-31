// Package newer finds out whether there is a newer Spareshelf than the one that runs.
//
// It asks GitHub for the number of the newest release, and does nothing else: nothing is
// downloaded, and nothing of what GitHub answers but that number is ever used.
package newer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// GitHub is where its releases are asked for.
const GitHub = "https://api.github.com"

const timeout = 10 * time.Second

// biggest is how much of an answer is read. What is new in a release comes with it.
const biggest = 2 << 20

// client goes on to another address only on the same server, which is where GitHub sends
// whoever asks for a repository by the name that it had before.
var client = &http.Client{
	Timeout: timeout,
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if first := via[0].URL; len(via) > 3 || r.URL.Scheme != first.Scheme || r.URL.Host != first.Host {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

// UselessError is an answer that says nothing of any version. Asking again soon gets the same.
type UselessError struct{ why string }

func (e *UselessError) Error() string { return "GitHub answered with " + e.why }

// Release is the number of the newest release of a repository, "owner/name", as x.y.z, or
// "" where it has none. Drafts and trial versions are left out by GitHub. The error is a
// *UselessError where GitHub did answer.
//
// at is GitHub, or what stands in for it in a test.
func Release(ctx context.Context, at, repository string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at+"/repos/"+repository+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	// GitHub takes no request without a name in it. Which version asks is none of its business.
	req.Header.Set("User-Agent", "Spareshelf")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Close = true // the next one is tomorrow

	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*neturl.Error](err); ok {
			err = ue.Err
		}
		return "", fmt.Errorf("ask GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", &UselessError{resp.Status}
	}
	var is struct {
		Tag string `json:"tag_name"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, biggest))
	if err != nil {
		return "", fmt.Errorf("read what GitHub answered: %w", err)
	}
	if json.Unmarshal(body, &is) != nil {
		return "", &UselessError{"something that can't be read"}
	}
	n, ok := numbers(is.Tag)
	if !ok {
		return "", &UselessError{"a release whose name is no version"}
	}
	return fmt.Sprintf("%d.%d.%d", n[0], n[1], n[2]), nil
}

// Than reports whether a is a newer version than b. Where either is no version, as with a
// Spareshelf that a bare `go build` made, it is not.
func Than(a, b string) bool {
	x, ok := numbers(a)
	y, too := numbers(b)
	return ok && too && slices.Compare(x, y) > 0
}

// IsVersion reports whether s is a release's number.
func IsVersion(s string) bool {
	_, ok := numbers(s)
	return ok
}

var version = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

func numbers(s string) ([]int, bool) {
	m := version.FindStringSubmatch(s)
	if m == nil {
		return nil, false
	}
	out := make([]int, 3)
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}
