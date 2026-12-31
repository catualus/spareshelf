// Package health pings a dead-man's-switch monitor after scheduled runs.
//
// The point of the ping is what it catches. An alert built on errors only tells
// you about backups that ran and failed; it says nothing about backups that
// stopped running — the application crashed, the machine has been off for a
// fortnight, the scheduler was paused and forgotten. Those are the failures
// that actually lose data, and they produce no error to alert on. A monitor
// that expects a ping every day and shouts when one does not arrive catches
// both, so silence is the alert.
package health

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"
)

// Result is what happened, which decides the endpoint the ping goes to.
type Result int

const (
	// Start marks a run beginning, which lets the monitor measure duration and
	// notice a run that began and never finished.
	Start Result = iota
	// Success resets the monitor's timer.
	Success
	// Fail raises the alert immediately rather than waiting for the timeout.
	Fail
	// Wait is that nobody can say yet. Nothing is sent, so the monitor's timer
	// goes on, and what does not clear up is noticed all the same.
	Wait
)

// Timeout is short on purpose. A monitoring ping must never be able to delay or
// fail the backup it is reporting on.
const Timeout = 10 * time.Second

// Ping reports a run to a healthchecks.io-style URL. An empty url is not
// configured and not an error, and nothing is sent of a run that has to Wait.
//
// The body carries the message, which is what shows in the monitor's UI — an
// alert that says which source failed and why is worth far more than one that
// only says something did.
func Ping(ctx context.Context, url string, r Result, message string) error {
	url = strings.TrimSpace(url)
	if url == "" || r == Wait {
		return nil
	}
	endpoint, err := Endpoint(url, r)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(message))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("User-Agent", "spareshelf")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// The URL's path is the check's secret: anyone holding it can ping or
		// silence the monitor, so it stays out of the error and the log.
		var ue *neturl.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("ping monitor at %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	// Drain so the connection can be reused rather than torn down each ping.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("ping monitor: %s", resp.Status)
	}
	return nil
}

// Endpoint is the URL a result is reported to. The suffix goes on the path, so
// a URL that carries a query — a slug URL with ?create=1, say — keeps it
// rather than ending up with "/fail" glued onto the query string.
func Endpoint(raw string, r Result) (string, error) {
	u, err := neturl.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		// Not echoed: the URL is the check's secret.
		return "", errors.New("the monitoring URL is not a valid http(s) URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	switch r {
	case Start:
		u.Path += "/start"
	case Fail:
		u.Path += "/fail"
	}
	u.RawPath = ""
	return u.String(), nil
}
