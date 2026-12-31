package health

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestEndpoint(t *testing.T) {
	cases := []struct {
		in   string
		r    Result
		want string
	}{
		{"https://hc-ping.com/abc", Success, "https://hc-ping.com/abc"},
		{"https://hc-ping.com/abc/", Fail, "https://hc-ping.com/abc/fail"},
		{" https://hc-ping.com/abc ", Start, "https://hc-ping.com/abc/start"},
		{"https://hc-ping.com/key/backups?create=1", Fail, "https://hc-ping.com/key/backups/fail?create=1"},
	}
	for _, c := range cases {
		got, err := Endpoint(c.in, c.r)
		if err != nil || got != c.want {
			t.Errorf("Endpoint(%q, %v) = %q, %v; want %q", c.in, c.r, got, err, c.want)
		}
	}
	if _, err := Endpoint("not a url", Success); err == nil {
		t.Error("expected an error for a URL with no scheme or host")
	}
}

// Whatever arrives at the plain address says that all is well. So nothing may, while
// nobody can say whether it is.
func TestNothingIsSentWhileNobodyCanSay(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = append(got, r.URL.Path) }))
	defer srv.Close()
	for _, r := range []Result{Wait, Success, Fail} {
		if err := Ping(t.Context(), srv.URL+"/abc", r, "all of it"); err != nil {
			t.Error(err)
		}
	}
	if want := []string{"/abc", "/abc/fail"}; !slices.Equal(got, want) {
		t.Errorf("the monitor heard %q, want %q", got, want)
	}
}
