package newer

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThan(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.7.0", "0.6.0", true},
		{"0.10.0", "0.9.9", true}, // as numbers, and not as words
		{"v1.0.0", "0.99.99", true},
		{"0.6.1", "0.6.0", true},
		{"0.6.0", "0.6.0", false},
		{"0.5.9", "0.6.0", false},
		{"", "0.6.0", false},
		{"0.7.0", "dev", false},
		{"0.7.0-beta", "0.6.0", false},
		{"99999999999999999999.0.0", "0.6.0", false},
	} {
		if got := Than(c.a, c.b); got != c.want {
			t.Errorf("Than(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestRelease(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("it went on to another server, for %s", r.URL)
	}))
	defer elsewhere.Close()

	for _, c := range []struct {
		name   string
		answer func(w http.ResponseWriter, r *http.Request)
		want   string
		err    string
	}{
		{"a release", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"v0.7.0","html_url":"https://bad.example/","body":"` + strings.Repeat("new ", 30_000) + `"}`))
		}, "0.7.0", ""},
		{"no release, or no such repository", http.NotFound, "", ""},
		{"too many requests", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, "", "403"},
		{"GitHub is down", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, "", "502"},
		{"the page of a hotel's network", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }, "", "can't be read"},
		{"no version", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"nightly"}`)) }, "", "no version"},
		{"nothing in it", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, "", "no version"},
		{"an answer without an end", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"body":"` + strings.Repeat("x", biggest) + `","tag_name":"v9.0.0"}`))
		}, "", "can't be read"},
		{"the repository has another name now", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repositories/7/releases/latest" {
				_, _ = w.Write([]byte(`{"tag_name":"0.8.0"}`))
				return
			}
			http.Redirect(w, r, "/repositories/7/releases/latest", http.StatusMovedPermanently)
		}, "0.8.0", ""},
		{"sent to somebody else", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL, http.StatusFound)
		}, "", "302"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.UserAgent() != "Spareshelf" || r.URL.RawQuery != "" {
					t.Errorf("asked with %s %s by %q", r.Method, r.URL, r.UserAgent())
				}
				if p := r.URL.Path; p != "/repos/ann/shelf/releases/latest" && p != "/repositories/7/releases/latest" {
					t.Errorf("asked for %s", p)
				}
				c.answer(w, r)
			}))
			defer s.Close()
			got, err := Release(t.Context(), s.URL, "ann/shelf")
			if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("got %q, %v", got, err)
			}
			if _, useless := errors.AsType[*UselessError](err); err != nil && !useless {
				t.Errorf("GitHub did answer, and this says that it didn't: %v", err)
			}
		})
	}
}

func TestNoNetwork(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	_, err := Release(t.Context(), s.URL, "ann/shelf")
	if _, useless := errors.AsType[*UselessError](err); err == nil || useless {
		t.Errorf("nobody was there to answer, and it says %v", err)
	}
}
