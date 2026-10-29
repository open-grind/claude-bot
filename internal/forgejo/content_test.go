package forgejo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const headSHA = "604c7d08ed9e69729b643b30efafd24729e5629e"

func readAll(t *testing.T, body io.ReadCloser) string {
	t.Helper()
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestArchiveStreamsWithLength(t *testing.T) {
	const archive = "\x1f\x8b\x08\x00fake gzip bytes"
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/archive/" + headSHA + ".tar.gz": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
			_, _ = io.WriteString(w, archive)
		},
	})
	body, size, err := c.Archive(context.Background(), "owner1", "pub", headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, body); got != archive || size != int64(len(archive)) {
		t.Fatalf("archive = %q (size %d)", got, size)
	}
	if r := f.only(); r.auth != "token "+testToken {
		t.Fatalf("request = %+v", r)
	}
}

func TestPullDiffSizeUnknownWhenChunked(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/4.diff": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "diff --git a/x b/x\n")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "+y\n")
		},
	})
	body, size, err := c.PullDiff(context.Background(), "owner1", "pub", 4)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, body); got != "diff --git a/x b/x\n+y\n" || size != -1 {
		t.Fatalf("diff = %q (size %d), want the whole body with an unknown size", got, size)
	}
}

func TestRawEscapesEachSegment(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/raw/docs/my%20notes/a%23b%3F.md": reply(200, "notes"),
	})
	body, size, err := c.Raw(context.Background(), "owner1", "pub", "docs/my notes/a#b?.md", headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, body); got != "notes" || size != 5 {
		t.Fatalf("raw = %q (size %d)", got, size)
	}
	if q := f.only().query; q != "ref="+headSHA {
		t.Fatalf("query = %q", q)
	}
}

type trackedBody struct {
	io.Reader
	closed *atomic.Bool
}

func (b trackedBody) Close() error {
	b.closed.Store(true)
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestStreamErrorsAreTypedAndClosed(t *testing.T) {
	c := New("http://forgejo.invalid", testToken, "test")
	var closed atomic.Bool
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       trackedBody{Reader: strings.NewReader(`{"message":"unrecognized repository reference: deadbeef"}`), closed: &closed},
			Request:    r,
		}, nil
	})
	_, _, err := c.Archive(context.Background(), "owner1", "pub", "deadbeef")
	var fe *Error
	if !errors.As(err, &fe) || fe.StatusCode != http.StatusNotFound || fe.Message != "unrecognized repository reference: deadbeef" {
		t.Fatalf("err = %v", err)
	}
	if !closed.Load() {
		t.Fatal("error response body was not closed")
	}
}

func treePage(n, total, from int) string {
	entries := make([]string, n)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"path":"many/f%d.txt","mode":"100644","type":"blob","size":%d,"sha":"x"}`, from+i, from+i)
	}
	return fmt.Sprintf(`{"sha":"%s","tree":[%s],"truncated":true,"page":1,"total_count":%d}`, headSHA, strings.Join(entries, ","), total)
}

func TestGitTreePaginatesUntilTotalCount(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/outsider/fe-probe-big/git/trees/" + headSHA: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("page") {
			case "1":
				_, _ = io.WriteString(w, treePage(1000, 1003, 0))
			case "2":
				_, _ = io.WriteString(w, treePage(3, 1003, 1000))
			default:
				t.Errorf("unexpected page %s: truncated stays true on the last page, so total_count decides", r.URL.Query().Get("page"))
				_, _ = io.WriteString(w, `{"tree":[],"truncated":false,"total_count":1003}`)
			}
		},
	})
	entries, err := c.GitTree(context.Background(), "outsider", "fe-probe-big", headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1003 || entries[1002] != (TreeEntry{Path: "many/f1002.txt", Mode: "100644", Type: "blob", Size: 1002}) {
		t.Fatalf("got %d entries, last %+v", len(entries), entries[len(entries)-1])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 2 {
		t.Fatalf("requests = %d", len(f.requests))
	}
	query, _ := url.ParseQuery(f.requests[1].query)
	if want := (url.Values{"recursive": {"true"}, "per_page": {"1000"}, "page": {"2"}}); !reflect.DeepEqual(query, want) {
		t.Fatalf("query = %v, want %v", query, want)
	}
}

func TestGitTreeStopsOnEmptyPage(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/git/trees/" + headSHA: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				_, _ = io.WriteString(w, treePage(2, 5, 0))
				return
			}
			_, _ = io.WriteString(w, `{"tree":null,"truncated":false,"total_count":5}`)
		},
	})
	entries, err := c.GitTree(context.Background(), "owner1", "pub", headSHA)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %d, err = %v", len(entries), err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 2 {
		t.Fatalf("requests = %d", len(f.requests))
	}
}

func TestBranchEscapesSlashes(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/branches/feature%2Ftrim-name": reply(200, `{"name":"feature/trim-name","commit":{"id":"`+headSHA+`","message":"greet: trim"}}`),
	})
	b, err := c.Branch(context.Background(), "owner1", "pub", "feature/trim-name")
	if err != nil {
		t.Fatal(err)
	}
	if b != (RepoBranch{Name: "feature/trim-name", Commit: CommitRef{ID: headSHA}}) {
		t.Fatalf("branch = %+v", b)
	}
	if r := f.only(); r.auth != "token "+testToken {
		t.Fatalf("request = %+v", r)
	}
}
