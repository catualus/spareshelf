package remote

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// S3 is storage that speaks S3, as one access key sees it.
type S3 struct {
	// Endpoint is where it is, "https://s3.eu-central-1.amazonaws.com".
	Endpoint string
	// Region is the one a request is signed for, or "" to find it out.
	Region      string
	Key, Secret string

	anywhere bool
	guess    string // the region to begin with where none is set

	mu    sync.Mutex
	found map[string]string // the region that turned out to be right for a bucket
}

// Anywhere is the same key for any bucket, whichever region that is in. It goes to
// where the bucket is, even for a provider with whom restic would not. The region
// that somebody set is right for one bucket, and here only the first guess.
func (s *S3) Anywhere() *S3 {
	return &S3{Endpoint: s.Endpoint, Key: s.Key, Secret: s.Secret, anywhere: true, guess: s.region("")}
}

// S3Error is the storage's no.
type S3Error struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
	Region  string `xml:"Region"`
	// Endpoint is where it says that the bucket is. Nothing is ever sent there; it
	// only has the region in it.
	Endpoint string `xml:"Endpoint"`
}

// Error is what it says for people, which is also what restic would pass on.
func (e *S3Error) Error() string {
	return cmp.Or(e.Message, e.Code, "the storage answered "+strconv.Itoa(e.Status))
}

// Is lets the storage's no be asked about like one of this PC's own.
func (e *S3Error) Is(target error) bool {
	return e.Status == http.StatusNotFound && target == fs.ErrNotExist ||
		e.Status == http.StatusForbidden && target == fs.ErrPermission
}

// The most that is read of an answer. A page of a list has a thousand names.
const maxAnswer = 16 << 20

// Buckets is every bucket the key can see the name of.
func (s *S3) Buckets(ctx context.Context) ([]string, error) {
	data, err := s.do(ctx, http.MethodGet, "", "", nil, nil)
	if err != nil {
		return nil, err
	}
	var is struct {
		Names []string `xml:"Buckets>Bucket>Name"`
	}
	if err := xml.Unmarshal(data, &is); err != nil {
		return nil, notS3(err)
	}
	return is.Names, nil
}

// notS3 is an answer that is not in S3's language: a web page, most of the time.
func notS3(err error) error { return fmt.Errorf("what answers there is not S3: %w", err) }

// page is one page of what is in a bucket.
type page struct {
	spelling
	Files []struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
		// Changed is read as text: a date that is written in some other way is one that
		// is not known, and no reason to do without the rest.
		Changed string `xml:"LastModified"`
	} `xml:"Contents"`
	Folders []string `xml:"CommonPrefixes>Prefix"`
	More    bool     `xml:"IsTruncated"`
	Next    string   `xml:"NextContinuationToken"`
}

// spelling is how the names in a list are written. A name can have anything in it, and XML
// has no way to write some of that: one file called so, and nobody could read the list. So
// they are asked for as in an address, which not every provider knows of. One that does
// says so.
type spelling struct {
	As string `xml:"EncodingType"`
}

func spelled(q url.Values) { q.Set("encoding-type", "url") }

func (s spelling) name(written string) (string, error) {
	if s.As != "url" {
		return written, nil
	}
	name, err := url.QueryUnescape(written)
	if err != nil {
		return "", notS3(err)
	}
	return name, nil
}

// changed is when a file was stored, or zero.
func changed(said string) time.Time {
	at, err := time.Parse(time.RFC3339, said)
	if err != nil {
		return time.Time{}
	}
	return at
}

func (s *S3) page(ctx context.Context, bucket string, q url.Values) (page, error) {
	q.Set("list-type", "2")
	spelled(q)
	data, err := s.do(ctx, http.MethodGet, bucket, "", q, nil)
	if err != nil {
		return page{}, err
	}
	var p page
	if err := xml.Unmarshal(data, &p); err != nil {
		return page{}, notS3(err)
	}
	for i := range p.Files {
		if p.Files[i].Key, err = p.name(p.Files[i].Key); err != nil {
			return page{}, err
		}
	}
	for i := range p.Folders {
		if p.Folders[i], err = p.name(p.Folders[i]); err != nil {
			return page{}, err
		}
	}
	if p.More && p.Next == "" {
		return page{}, errors.New("the storage says there is more in the bucket, and not where to go on")
	}
	return p, nil
}

// List is what is in a folder of a bucket, or at the top of it when dir is "".
// At most a page of it: this is to see whether anything is there, and what.
func (s *S3) List(ctx context.Context, bucket, dir string) ([]Entry, error) {
	under := ""
	if dir != "" {
		under = strings.Trim(dir, "/") + "/"
	}
	p, err := s.page(ctx, bucket, url.Values{"prefix": {under}, "delimiter": {"/"}})
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, f := range p.Folders {
		out = append(out, Entry{Name: strings.TrimSuffix(strings.TrimPrefix(f, under), "/"), Dir: true})
	}
	for _, f := range p.Files {
		if name := strings.TrimPrefix(f.Key, under); name != "" { // some keep the folder itself as a file
			out = append(out, Entry{Name: name, Size: f.Size, Changed: changed(f.Changed)})
		}
	}
	return out, nil
}

// Older is what a folder of a bucket still has older versions of, or the whole
// bucket when dir is "": files that were deleted, or replaced. No other list has
// them, and whoever may read the bucket can get them back. What is there now is in
// it as well, and what has nothing left but the mark that it was deleted is not. At
// most a page of it, and nothing where the storage has no list of that kind.
func (s *S3) Older(ctx context.Context, bucket, dir string) ([]string, error) {
	q := url.Values{"versions": {""}}
	spelled(q)
	if dir != "" {
		q.Set("prefix", strings.Trim(dir, "/")+"/")
	}
	data, err := s.do(ctx, http.MethodGet, bucket, "", q, nil)
	var no *S3Error
	if errors.As(err, &no) && no.Status < 500 || no != nil && no.Status == http.StatusNotImplemented {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var is struct {
		spelling
		Files []string `xml:"Version>Key"`
	}
	if err := xml.Unmarshal(data, &is); err != nil {
		return nil, notS3(err)
	}
	names := is.Files
	for i := range names {
		if names[i], err = is.name(names[i]); err != nil {
			return nil, err
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// Each goes through every file in a folder of a bucket, by its path from there, or in all
// of the bucket when dir is "".
func (s *S3) Each(ctx context.Context, bucket, dir string, do func(name string, e Entry)) error {
	q, under := url.Values{}, ""
	if dir != "" {
		under = strings.Trim(dir, "/") + "/"
		q.Set("prefix", under)
	}
	files := 0
	for empty := 0; empty < 100*nothingNew; empty++ { // deleted files can fill whole pages with nothing
		p, err := s.page(ctx, bucket, q)
		if err != nil {
			return err
		}
		for _, f := range p.Files {
			empty = -1
			name := strings.TrimPrefix(f.Key, under)
			if f.Size == 0 && (name == "" || strings.HasSuffix(name, "/")) {
				continue // some keep a folder as a file
			}
			do(name, Entry{Name: name[strings.LastIndex(name, "/")+1:], Size: f.Size, Changed: changed(f.Changed)})
		}
		switch files += len(p.Files); {
		case !p.More:
			return nil
		case files > maxCounted:
			return tooMuch(bucket + "/" + dir)
		}
		q.Set("continuation-token", p.Next)
	}
	return fmt.Errorf("%s/%s: the storage's list goes on, and there is nothing in it", bucket, dir)
}

// Read is a whole file, which may be no larger than most.
func (s *S3) Read(ctx context.Context, bucket, name string, most int64) ([]byte, error) {
	data, err := s.do(ctx, http.MethodGet, bucket, name, nil, nil)
	if err == nil && int64(len(data)) > most {
		return nil, fmt.Errorf("%s: %w", name, ErrTooLarge)
	}
	return data, err
}

// Write puts data into a file, in place of what was in it.
func (s *S3) Write(ctx context.Context, bucket, name string, data []byte) error {
	_, err := s.do(ctx, http.MethodPut, bucket, name, nil, append([]byte{}, data...))
	return err
}

// Remove deletes a file. One that is not there is no error, as S3 has it.
func (s *S3) Remove(ctx context.Context, bucket, name string) error {
	_, err := s.do(ctx, http.MethodDelete, bucket, name, nil, nil)
	return err
}

// region is the one to sign for: what was given, what turned out to be right for
// that bucket, what the address says, or the one that means "any" to whoever has
// only one.
func (s *S3) region(bucket string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cmp.Or(s.Region, s.found[bucket], s.guess, inAddress(s.Endpoint), "us-east-1")
}

// aRegion is what a region can be called. The storage says it, and it becomes part
// of an address.
var aRegion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,60}$`)

// address is where a region is asked. Some providers have one for each of them,
// and say nothing about a bucket at another region's. Amazon is one, and with
// Amazon restic goes to the right one by itself.
func (s *S3) address(region string) string {
	scheme, host, _ := strings.Cut(s.Endpoint, "://")
	if !strings.HasPrefix(host, "s3.") || !aRegion.MatchString(region) || region == inAddress(s.Endpoint) {
		return s.Endpoint
	}
	for _, of := range regional {
		if of = "." + of + ".com"; strings.HasSuffix(host, of) && (s.anywhere || of == ".amazonaws.com") {
			return scheme + "://s3." + region + of
		}
	}
	return s.Endpoint
}

// regional are the providers with addresses like "s3.eu-central-1.amazonaws.com".
var regional = []string{"amazonaws", "backblazeb2", "wasabisys"}

// inAddress is the region in an address such as "s3.eu-central-1.amazonaws.com",
// or "" for one that has none in it that is known to be one.
func inAddress(endpoint string) string {
	_, host, _ := strings.Cut(endpoint, "://")
	host, _, _ = strings.Cut(host, ":")
	at := strings.Split(host, ".")
	switch {
	case strings.HasSuffix(host, ".r2.cloudflarestorage.com"):
		return "auto"
	case strings.HasSuffix(host, ".your-objectstorage.com"), strings.HasSuffix(host, ".digitaloceanspaces.com"):
		return at[0]
	case len(at) == 4 && at[0] == "s3" && slices.Contains(regional, at[2]):
		return at[1]
	}
	return ""
}

// do makes one request, and once more when the answer is that it was signed for
// another region than the one the bucket is in.
func (s *S3) do(ctx context.Context, method, bucket, key string, q url.Values, data []byte) ([]byte, error) {
	region := s.region(bucket)
	out, err := s.once(ctx, region, method, bucket, key, q, data)
	var no *S3Error
	if errors.As(err, &no) && aRegion.MatchString(no.Region) && no.Region != region && s.Region == "" {
		s.mu.Lock()
		if s.found == nil {
			s.found = map[string]string{}
		}
		s.found[bucket] = no.Region
		s.mu.Unlock()
		return s.once(ctx, no.Region, method, bucket, key, q, data)
	}
	return out, err
}

func (s *S3) once(ctx context.Context, region, method, bucket, key string, q url.Values, data []byte) ([]byte, error) {
	at := "/"
	if bucket != "" {
		// The bucket in the path, and not in front of the address: that way it
		// works for every provider, and for a server without a name of its own.
		at += escape(bucket)
		if key != "" {
			at += "/" + escape(key)
		}
	}
	to := s.address(region) + at
	if len(q) > 0 {
		to += "?" + query(q)
	}
	r, err := http.NewRequestWithContext(ctx, method, to, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if method == http.MethodPut {
		// A bucket that keeps everything for some time takes nothing without this.
		sum := md5.Sum(data)
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	}
	s.sign(r, region, at, query(q), data, time.Now())
	resp, err := client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		// Without the address, which is long and has every parameter in it.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, err
	case len(got) > maxAnswer:
		return nil, fmt.Errorf("%s: %w", cmp.Or(key, bucket), ErrTooLarge)
	case resp.StatusCode/100 == 2:
		return got, nil
	}
	no := &S3Error{}
	if xml.Unmarshal(got, no) != nil {
		*no = S3Error{}
	}
	no.Status = resp.StatusCode
	no.Code, no.Message = brief(no.Code), brief(no.Message)
	no.Region = cmp.Or(resp.Header.Get("X-Amz-Bucket-Region"), no.Region,
		inAddress("://"+strings.TrimPrefix(no.Endpoint, bucket+".")))
	return nil, no
}

// client never follows the storage somewhere else: a request is signed for one
// address, and what it carries is meant for no other. As many connections stay open as
// there are requests at once. Of two, Go's own number, the rest would each time be made
// anew.
var client = &http.Client{
	Transport: func() http.RoundTripper {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = sideBySide
		return t
	}(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// sign puts Amazon's fourth kind of signature on a request, the one every
// provider takes.
func (s *S3) sign(r *http.Request, region, path, query string, data []byte, now time.Time) {
	day, at := now.UTC().Format("20060102"), now.UTC().Format("20060102T150405Z")
	sum := sha256.Sum256(data)
	body := hex.EncodeToString(sum[:])
	r.Header.Set("X-Amz-Date", at)
	r.Header.Set("X-Amz-Content-Sha256", body)

	const signed = "host;x-amz-content-sha256;x-amz-date"
	asked := sha256.Sum256([]byte(strings.Join([]string{r.Method, path, query,
		"host:" + r.URL.Host, "x-amz-content-sha256:" + body, "x-amz-date:" + at, "", signed, body}, "\n")))
	scope := day + "/" + region + "/s3/aws4_request"
	text := strings.Join([]string{"AWS4-HMAC-SHA256", at, scope, hex.EncodeToString(asked[:])}, "\n")

	key := []byte("AWS4" + s.Secret)
	for _, part := range []string{day, region, "s3", "aws4_request", text} {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	r.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%x",
		s.Key, scope, signed, key))
}

// query is a request's parameters in the order and the spelling they are signed
// in.
func query(q url.Values) string {
	var parts []string
	for name, values := range q {
		for _, v := range values {
			parts = append(parts, strings.ReplaceAll(escape(name), "/", "%2F")+"="+strings.ReplaceAll(escape(v), "/", "%2F"))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}

// escape writes a path the way it is signed: everything but letters, digits,
// these four signs and the slash as its number.
func escape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.~/", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}
