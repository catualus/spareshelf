package remote

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// Amazon's own examples, from "Signature Calculations for the Authorization
// Header".
func TestSignature(t *testing.T) {
	s := &S3{Key: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		query url.Values
		want  string
	}{
		{url.Values{"lifecycle": {""}}, "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{url.Values{"max-keys": {"2"}, "prefix": {"J"}}, "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		q := query(c.query)
		r, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/?"+q, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.sign(r, "us-east-1", "/", q, nil, at)
		if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.want) {
			t.Errorf("%s: %s, want the signature %s", q, got, c.want)
		}
	}
}

func TestABucket(t *testing.T) {
	root := t.TempDir()
	want := layout(t, filepath.Join(root, "hers", "my backups", "pc"))
	put(t, filepath.Join(root, "his", "spareshelf", "config"), 155)
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRET/KEY+1", root)
	ctx := t.Context()
	s := &S3{Endpoint: "http://127.0.0.1:" + port, Key: "KEYID", Secret: "SECRET/KEY+1"}

	if got, err := s.Buckets(ctx); err != nil || !slices.Equal(got, []string{"hers", "his"}) {
		t.Errorf("buckets: %v, %v", got, err)
	}
	f := s.In("hers", "my backups/pc")
	counted(t, f, filepath.Join(root, "hers", "my backups", "pc"), want)
	counted(t, s.In("hers", ""), filepath.Join(root, "hers"), want)
	if n, err := Size(ctx, s.In("hers", "elsewhere")); n != 0 || err != nil {
		t.Errorf("a folder that is not there holds %d, %v", n, err)
	}
	if in, err := s.List(ctx, "hers", ""); err != nil || len(in) != 1 || in[0] != (Entry{Name: "my backups", Dir: true}) {
		t.Errorf("at the top: %+v, %v", in, err)
	}
	if in, err := s.List(ctx, "hers", "my backups/pc"); err != nil || len(in) != 4 {
		t.Errorf("in the folder: %+v, %v", in, err)
	}

	const name = `a file, with "all" sorts & signs + ü (1)~*'!`
	if err := f.Write(ctx, name, []byte("12345")); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Read(ctx, name, 5); string(got) != "12345" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := f.Read(ctx, name, 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte too many: %v", err)
	}
	if err := f.Remove(ctx, name); err != nil {
		t.Error(err)
	}
	if _, err := f.Read(ctx, name, 5); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleted, and still there: %v", err)
	}
	if _, err := Size(ctx, s.In("no-such-bucket", "x")); err == nil {
		t.Error("a bucket that is not there has a size")
	}

	s.Secret = "a guess"
	_, err := Size(ctx, s.In("hers", "my backups/pc"))
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("with another secret: %v", err)
	} else if said := restic.Explain(err.Error()); !strings.Contains(said, "The storage refused the") {
		t.Errorf("with another secret it says %q", said)
	}
}

// More than a thousand files come in pages.
func TestALongListInABucket(t *testing.T) {
	const files = 2500
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		from := 0
		fmt.Sscan(r.URL.Query().Get("continuation-token"), &from)
		to := min(from+1000, files)
		fmt.Fprintf(w, "<ListBucketResult><IsTruncated>%v</IsTruncated><NextContinuationToken>%d</NextContinuationToken>", to < files, to)
		for i := from; i < to; i++ {
			fmt.Fprintf(w, "<Contents><Key>spareshelf/%d</Key><Size>2</Size></Contents>", i)
		}
		fmt.Fprint(w, "</ListBucketResult>")
	}))
	defer srv.Close()
	n, err := Size(t.Context(), (&S3{Endpoint: srv.URL, Key: "k", Secret: "s"}).In("b", "spareshelf"))
	if n != 2*files || err != nil || asked != 3 {
		t.Errorf("%d in %d pages, %v", n, asked, err)
	}
}

// Most people do not know the region of their bucket. The storage does.
func TestTheRegionOfABucket(t *testing.T) {
	var tried []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, scope, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=k/")
		region := strings.Split(scope, "/")[1]
		tried = append(tried, region)
		if region != "eu-north-1" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<Error><Code>AuthorizationHeaderMalformed</Code><Message>The authorization header is "+
				"malformed; the region 'us-east-1' is wrong; expecting 'eu-north-1'</Message><Region>eu-north-1</Region></Error>")
			return
		}
		fmt.Fprint(w, "<ListBucketResult></ListBucketResult>")
	}))
	defer srv.Close()
	s := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}
	for range 2 {
		if _, err := s.List(t.Context(), "b", ""); err != nil {
			t.Error(err)
		}
	}
	if want := []string{"us-east-1", "eu-north-1", "eu-north-1"}; !slices.Equal(tried, want) {
		t.Errorf("signed for %v, want %v", tried, want)
	}
	// One that somebody typed in is theirs to put right, and restic goes by it.
	s = &S3{Endpoint: srv.URL, Key: "k", Secret: "s", Region: "mars"}
	if _, err := s.List(t.Context(), "b", ""); err == nil || !strings.Contains(restic.Explain(err.Error()), "eu-north-1") {
		t.Errorf("with the wrong region typed in: %v", err)
	}
	for at, want := range map[string]string{
		"https://s3.eu-central-1.amazonaws.com":             "eu-central-1",
		"https://s3.us-west-004.backblazeb2.com":            "us-west-004",
		"https://s3.eu-central-2.wasabisys.com":             "eu-central-2",
		"https://fsn1.your-objectstorage.com":               "fsn1",
		"https://0123456789abcdef.r2.cloudflarestorage.com": "auto",
		"https://s3.amazonaws.com":                          "",
		"http://192.168.1.20:9000":                          "",
		"http://nas.local":                                  "",
	} {
		if got := inAddress(at); got != want {
			t.Errorf("%s is in %q, want %q", at, got, want)
		}
	}
}

// answers stands in for the network, so that a request to a real address is
// answered here and goes nowhere.
type answers func(*http.Request) *http.Response

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) { return a(r), nil }

// Amazon has an address for each region, and knows at none of them what is in a
// bucket of another. All it says is which region that is.
func TestABucketInAnotherRegion(t *testing.T) {
	var asked []string
	was := client.Transport
	t.Cleanup(func() { client.Transport = was })
	client.Transport = answers(func(r *http.Request) *http.Response {
		_, scope, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=k/")
		asked = append(asked, r.URL.Host+" "+strings.Split(scope, "/")[1])
		w := httptest.NewRecorder()
		if r.URL.Host != "s3.eu-north-1.amazonaws.com" {
			w.Header().Set("X-Amz-Bucket-Region", "eu-north-1")
			w.WriteHeader(http.StatusMovedPermanently)
			fmt.Fprint(w, "<Error><Code>PermanentRedirect</Code><Endpoint>elsewhere.example</Endpoint></Error>")
		}
		fmt.Fprint(w, "<ListBucketResult></ListBucketResult>")
		return w.Result()
	})

	const near, far = "s3.us-east-1.amazonaws.com us-east-1", "s3.eu-north-1.amazonaws.com eu-north-1"
	for _, c := range []struct {
		name string
		s    *S3
		want []string // where it asks, twice, and what it signs for
	}{
		{"typed without a region", &S3{Endpoint: "https://s3.amazonaws.com"}, []string{near, far, far}},
		{"in one region", &S3{Endpoint: "https://s3.us-east-1.amazonaws.com"}, []string{near, far, far}},
		{"in the right one", &S3{Endpoint: "https://s3.eu-north-1.amazonaws.com"}, []string{far, far}},
		{"with the right one set", &S3{Endpoint: "https://s3.amazonaws.com", Region: "eu-north-1"}, []string{far, far}},
		{"with another one set", (&S3{Endpoint: "https://s3.amazonaws.com", Region: "us-east-1"}).Anywhere(), []string{near, far, far}},
	} {
		asked, c.s.Key, c.s.Secret = nil, "k", "s"
		for range 2 {
			if _, err := c.s.List(t.Context(), "b", ""); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		if !slices.Equal(asked, c.want) {
			t.Errorf("%s: asked %q, want %q", c.name, asked, c.want)
		}
	}
	s := &S3{Endpoint: "https://s3.amazonaws.com", Region: "us-east-1", Key: "k", Secret: "s"}
	if _, err := s.List(t.Context(), "b", ""); err == nil {
		t.Error("the region that was set is wrong, and nothing is said")
	}
	// Whatever a storage calls its region, the request goes to Amazon or stays.
	for region, want := range map[string]string{
		"eu-north-1":             "https://s3.eu-north-1.amazonaws.com",
		"x.example/":             "https://s3.amazonaws.com",
		"x@x.example#":           "https://s3.amazonaws.com",
		strings.Repeat("a", 100): "https://s3.amazonaws.com",
	} {
		if got := (&S3{Endpoint: "https://s3.amazonaws.com"}).address(region); got != want {
			t.Errorf("%q is asked at %s, want %s", region, got, want)
		}
	}
	// restic goes to one address with everybody else, and so do its own bucket's
	// requests here. For any other bucket the right one is asked.
	const wasabi, there = "https://s3.eu-central-1.wasabisys.com", "https://s3.us-east-2.wasabisys.com"
	s = &S3{Endpoint: wasabi}
	if got, wide := s.address("us-east-2"), s.Anywhere().address("us-east-2"); got != wasabi || wide != there {
		t.Errorf("with another provider it is asked at %s and %s", got, wide)
	}
	if got := (&S3{Endpoint: "http://127.0.0.1:9000"}).Anywhere().address("us-east-2"); got != "http://127.0.0.1:9000" {
		t.Errorf("a server of one's own is asked at %s", got)
	}
	client.Transport = answers(func(*http.Request) *http.Response {
		w := httptest.NewRecorder()
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, "<Error><Code>TemporaryRedirect</Code><Endpoint>b.s3.us-east-2.wasabisys.com</Endpoint></Error>")
		return w.Result()
	})
	var no *S3Error
	if _, err := s.List(t.Context(), "b", ""); !errors.As(err, &no) || no.Region != "us-east-2" {
		t.Errorf("only the address says which region it is: %+v", no)
	}
}

// Deleted is not gone where a bucket keeps older versions.
func TestOlderVersions(t *testing.T) {
	status, says := http.StatusOK, "<ListVersionsResult><Version><Key>spareshelf/b</Key></Version><Version><Key>spareshelf/a</Key></Version>"+
		"<DeleteMarker><Key>spareshelf/b</Key></DeleteMarker><DeleteMarker><Key>spareshelf/c</Key></DeleteMarker></ListVersionsResult>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "encoding-type=url&prefix=spareshelf%2F&versions=" {
			t.Errorf("it asks for %s", r.URL.RawQuery)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, says)
	}))
	defer srv.Close()
	s := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}
	// Of c there is nothing left but the mark. A bucket that has stopped keeping versions makes those.
	if got, err := s.Older(t.Context(), "b", "spareshelf"); err != nil || !slices.Equal(got, []string{"spareshelf/a", "spareshelf/b"}) {
		t.Errorf("%q, %v", got, err)
	}
	for _, status = range []int{http.StatusForbidden, http.StatusBadRequest, http.StatusNotImplemented} {
		if got, err := s.Older(t.Context(), "b", "spareshelf"); err != nil || got != nil {
			t.Errorf("storage that says %d to that: %q, %v", status, got, err)
		}
	}
	status = http.StatusServiceUnavailable
	if _, err := s.Older(t.Context(), "b", "spareshelf"); err == nil {
		t.Error("storage that has no time right now counts as having none")
	}
}

// A name can have something in it that XML has no way to write. A provider that knows of
// that writes names as in an address when it is asked to, and says so. The others are read
// as they are.
func TestAnOddNameInABucket(t *testing.T) {
	for _, knows := range []bool{true, false} {
		files := map[string]bool{"spareshelf/100% a+b": true, "spareshelf/deep/ü & c": true}
		if knows {
			files["spareshelf/a \x01 b"] = true
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				delete(files, strings.TrimPrefix(r.URL.Path, "/b/"))
				w.WriteHeader(http.StatusNoContent)
				return
			}
			q := r.URL.Query()
			as, how := html.EscapeString, ""
			if knows && q.Get("encoding-type") == "url" {
				as, how = url.QueryEscape, "<EncodingType>url</EncodingType>"
			}
			fmt.Fprintf(w, "<Answer>%s", how)
			for _, name := range slices.Sorted(maps.Keys(files)) {
				switch in := strings.TrimPrefix(name, q.Get("prefix")); {
				case q.Has("versions"):
					fmt.Fprintf(w, "<Version><Key>%s</Key></Version>", as(name))
				case q.Has("delimiter") && strings.Contains(in, "/"):
					fmt.Fprintf(w, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", as(name[:strings.LastIndex(name, "/")+1]))
				default:
					fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>5</Size></Contents>", as(name))
				}
			}
			fmt.Fprint(w, "</Answer>")
		}))
		defer srv.Close()
		s, ctx := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}, t.Context()
		want := slices.Sorted(maps.Keys(files))
		var each, list []string
		if err := s.Each(ctx, "b", "spareshelf", func(name string, _ Entry) { each = append(each, "spareshelf/"+name) }); err != nil || !slices.Equal(each, want) {
			t.Errorf("a provider that knows of it, %v: it tells of %q, %v", knows, each, err)
		}
		in, err := s.List(ctx, "b", "spareshelf")
		for _, e := range in {
			list = append(list, e.Name)
		}
		if slices.Sort(list); err != nil || len(list) != len(want) || !slices.Contains(list, "deep") || !slices.Contains(list, "100% a+b") {
			t.Errorf("a provider that knows of it, %v: the list has %q, %v", knows, list, err)
		}
		if older, err := s.Older(ctx, "b", "spareshelf"); err != nil || !slices.Equal(older, want) {
			t.Errorf("a provider that knows of it, %v: of older ones it has %q, %v", knows, older, err)
		}
		if err := s.Clear(ctx, "b", "spareshelf", kept, func(int64) {}); err != nil || len(files) > 0 {
			t.Errorf("a provider that knows of it, %v: %v, and there is %q left", knows, err, slices.Sorted(maps.Keys(files)))
		}
	}
}

// Whoever has the storage may have it say anything.
func TestABucketWithoutAnEnd(t *testing.T) {
	says := "<IsTruncated>true</IsTruncated><NextContinuationToken>on</NextContinuationToken>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/x") {
			w.WriteHeader(http.StatusTeapot)
			fmt.Fprintf(w, "<Error><Message>%s</Message></Error>", strings.Repeat("no\n\u202e", 1<<16))
			return
		}
		fmt.Fprintf(w, "<ListBucketResult>%s</ListBucketResult>", says)
	}))
	defer srv.Close()
	s := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}
	if n, err := Size(t.Context(), s.In("b", "spareshelf")); err == nil {
		t.Errorf("it came to an end, with %d", n)
	}
	says = strings.Repeat("<Contents><Key>spareshelf/a</Key><Size>9223372036854775807</Size></Contents>", 3) +
		"<Contents><Key>spareshelf/a</Key><Size>-9223372036854775808</Size></Contents>"
	if n, err := Size(t.Context(), s.In("b", "spareshelf")); err != nil || n < 1<<59 {
		t.Errorf("more than there can be counts as %d, %v", n, err)
	}
	_, err := s.Read(t.Context(), "b", "x", 1)
	if err == nil || len(err.Error()) > 1000 || strings.ContainsAny(err.Error(), "\n\u202e") {
		t.Errorf("a long story: %.100q", err)
	}
}

// A bucket that keeps everything for some time wants to know what it is to get.
func TestWhatIsStoredSaysWhatItIs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The one of "data", from elsewhere.
		if r.Header.Get("Content-MD5") != "jXd/OF09/siBXSD3SWAm3A==" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	if err := (&S3{Endpoint: srv.URL, Key: "k", Secret: "s"}).Write(t.Context(), "b", "x", []byte("data")); err != nil {
		t.Error(err)
	}
}

// A request is meant for one address. Whoever answers there may not send it on.
func TestStorageThatSendsAway(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the request went on to another address")
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	s := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}
	if err := s.Write(t.Context(), "b", "x", []byte("data")); err == nil {
		t.Error("it counts as written")
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<html><p>Welcome")
	}))
	defer page.Close()
	_, err := (&S3{Endpoint: page.URL, Key: "k", Secret: "s"}).List(t.Context(), "b", "")
	if err == nil || !strings.Contains(err.Error(), "not S3") {
		t.Errorf("a web page: %v", err)
	}
}
