package forgejo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "test-token-0123456789"

type recorded struct {
	method string
	path   string
	query  string
	auth   string
	agent  string
	ctype  string
	body   string
}

type fakeForgejo struct {
	t        *testing.T
	mu       sync.Mutex
	requests []recorded
	routes   map[string]func(w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) (*fakeForgejo, *Client) {
	t.Helper()
	f := &fakeForgejo{t: t, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, New(srv.URL+"/", testToken, "forgejo-claude/test")
}

func (f *fakeForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{
		method: r.Method,
		path:   r.URL.EscapedPath(),
		query:  r.URL.RawQuery,
		auth:   r.Header.Get("Authorization"),
		agent:  r.Header.Get("User-Agent"),
		ctype:  r.Header.Get("Content-Type"),
		body:   string(body),
	})
	f.mu.Unlock()
	handler, ok := f.routes[r.Method+" "+r.URL.EscapedPath()]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"The target couldn't be found.","url":"http://localhost:3300/api/swagger"}`)
		return
	}
	handler(w, r)
}

func (f *fakeForgejo) only() recorded {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 1 {
		f.t.Fatalf("got %d requests, want 1: %+v", len(f.requests), f.requests)
	}
	return f.requests[0]
}

func reply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestCurrentUser(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user": reply(200, `{"id":8,"login":"claude-bot","is_admin":false,"email":"claude-bot@fcbot.test","username":"claude-bot"}`),
	})
	u, err := c.CurrentUser(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != 8 || u.Login != "claude-bot" || u.IsAdmin {
		t.Fatalf("user = %+v", u)
	}
	r := f.only()
	if r.auth != "token "+testToken {
		t.Errorf("Authorization = %q", r.auth)
	}
	if r.agent != "forgejo-claude/test" {
		t.Errorf("User-Agent = %q", r.agent)
	}
}

func TestAllowedReactions(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/settings/ui": reply(200, `{"allowed_reactions":["+1","-1","laugh","hooray","confused","heart","rocket","eyes"],"custom_emojis":["forgejo"]}`),
	})
	got, err := c.AllowedReactions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "+1,-1,laugh,hooray,confused,heart,rocket,eyes" {
		t.Fatalf("reactions = %q", got)
	}
}

func TestRepositoryByID(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repositories/3": reply(200, `{"id":3,"name":"orgrepo","full_name":"acme/orgrepo","html_url":"http://localhost:3300/acme/orgrepo","default_branch":"main","private":false,"internal":false,"owner":{"id":9,"login":"acme","visibility":"public"},"permissions":{"admin":false,"push":false,"pull":true}}`),
	})
	r, err := c.RepositoryByID(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	want := Repository{ID: 3, Name: "orgrepo", FullName: "acme/orgrepo", HTMLURL: "http://localhost:3300/acme/orgrepo", DefaultBranch: "main", Owner: User{ID: 9, Login: "acme", Visibility: "public"}, Permissions: &Permissions{Pull: true}}
	if !reflect.DeepEqual(r, want) || !r.Public() {
		t.Fatalf("repo = %+v, want %+v", r, want)
	}
	if f.only().auth != "token "+testToken {
		t.Error("repository lookup must be authenticated")
	}
	if _, err := c.RepositoryByID(context.Background(), 2); !IsNotFound(err) {
		t.Fatalf("missing repo err = %v, want not found", err)
	}
}

func TestRepositoryPublic(t *testing.T) {
	public := User{Visibility: "public"}
	tests := []struct {
		name string
		repo Repository
		want bool
	}{
		{"public", Repository{Owner: public}, true},
		{"private", Repository{Owner: public, Private: true}, false},
		{"internal", Repository{Owner: public, Internal: true}, false},
		{"limited owner", Repository{Owner: User{Visibility: "limited"}}, false},
		{"private owner", Repository{Owner: User{Visibility: "private"}}, false},
		{"unknown owner visibility", Repository{}, false},
	}
	for _, tt := range tests {
		if got := tt.repo.Public(); got != tt.want {
			t.Errorf("%s: Public() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestCreateIssueComment(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /api/v1/repos/owner1/pub/issues/3/comments": reply(201, `{"id":200,"html_url":"http://localhost:3300/owner1/pub/issues/3#issuecomment-200","body":"@maint\n\nhi","user":{"id":8,"login":"claude-bot"}}`),
	})
	comment, err := c.CreateIssueComment(context.Background(), "owner1", "pub", 3, "@maint\n\nhi")
	if err != nil {
		t.Fatal(err)
	}
	if comment.ID != 200 || comment.User.Login != "claude-bot" {
		t.Fatalf("comment = %+v", comment)
	}
	r := f.only()
	var sent map[string]string
	if err := json.Unmarshal([]byte(r.body), &sent); err != nil || sent["body"] != "@maint\n\nhi" || len(sent) != 1 {
		t.Fatalf("request body = %q", r.body)
	}
	if r.ctype != "application/json" {
		t.Errorf("Content-Type = %q", r.ctype)
	}
}

func TestErrorsAreTyped(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /api/v1/repos/owner1/pub/issues/7/comments": reply(403, `{"message":"You cannot change a locked issue.","url":"http://localhost:3300/api/swagger"}`),
		"POST /api/v1/repos/owner1/pub/issues/8/comments": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(500)
			_, _ = io.WriteString(w, "<html>panic</html>")
		},
	})
	_, err := c.CreateIssueComment(context.Background(), "owner1", "pub", 7, "x")
	var fe *Error
	if !errors.As(err, &fe) || fe.StatusCode != 403 || fe.Message != "You cannot change a locked issue." || IsNotFound(err) {
		t.Fatalf("err = %#v", err)
	}
	if want := "forgejo POST /repos/owner1/pub/issues/7/comments: status 403: You cannot change a locked issue."; err.Error() != want {
		t.Fatalf("message = %q, want %q", err.Error(), want)
	}
	_, err = c.CreateIssueComment(context.Background(), "owner1", "pub", 8, "x")
	if !errors.As(err, &fe) || fe.StatusCode != 500 || fe.Message != "" {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), "html") {
		t.Fatalf("error leaks the HTML body: %v", err)
	}
}

func TestErrorTruncatesLongMessages(t *testing.T) {
	long := strings.Repeat("é", 500)
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user": reply(400, `{"message":"`+long+`"}`),
	})
	_, err := c.CurrentUser(context.Background())
	var fe *Error
	if !errors.As(err, &fe) || len([]rune(fe.Message)) != maxMessageRunes+1 {
		t.Fatalf("message length = %d", len([]rune(fe.Message)))
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/v1/elsewhere", http.StatusSeeOther)
		},
	})
	_, err := c.CurrentUser(context.Background())
	var fe *Error
	if !errors.As(err, &fe) || fe.StatusCode != http.StatusSeeOther {
		t.Fatalf("err = %v, want 303 error", err)
	}
}

func TestCommentReactionsNullIsEmpty(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/issues/comments/29/reactions": reply(200, `null`),
	})
	got, err := c.commentReactions(context.Background(), "owner1", "pub", 29)
	if err != nil || len(got) != 0 {
		t.Fatalf("reactions = %v, err = %v", got, err)
	}
}

func TestAddCommentReactionListsFirst(t *testing.T) {
	const path = "/api/v1/repos/owner1/pub/issues/comments/29/reactions"
	tests := []struct {
		name     string
		existing string
		wantPost bool
	}{
		{"none yet", `null`, true},
		{"other user has it", `[{"content":"eyes","user":{"id":5,"login":"outsider"}}]`, true},
		{"bot has another", `[{"content":"rocket","user":{"id":8,"login":"claude-bot"}}]`, true},
		{"bot already has it", `[{"content":"eyes","user":{"id":8,"login":"Claude-Bot"}}]`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET " + path:  reply(200, tt.existing),
				"POST " + path: reply(201, `{"content":"eyes","user":{"id":8,"login":"claude-bot"}}`),
			})
			if err := c.AddCommentReaction(context.Background(), "owner1", "pub", 29, "claude-bot", "eyes"); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			posts := 0
			for _, r := range f.requests {
				if r.method == http.MethodPost {
					posts++
					if r.body != `{"content":"eyes"}` {
						t.Errorf("POST body = %q", r.body)
					}
				}
			}
			if f.requests[0].method != http.MethodGet {
				t.Errorf("first request = %s, want GET", f.requests[0].method)
			}
			if (posts == 1) != tt.wantPost || posts > 1 {
				t.Fatalf("posts = %d, wantPost %v", posts, tt.wantPost)
			}
		})
	}
}

func TestAddCommentReactionReportsListFailure(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){})
	if err := c.AddCommentReaction(context.Background(), "owner1", "pub", 404, "claude-bot", "eyes"); !IsNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}

func TestDecodeIssueCommentPayload(t *testing.T) {
	const body = `{"action":"created","issue":{"id":3,"number":3,"repository":{"id":1,"name":"pub","owner":"owner1","full_name":"owner1/pub"}},
"comment":{"id":29,"body":"@claude help","user":{"id":5,"login":"outsider"}},
"repository":{"id":1,"name":"pub","full_name":"owner1/pub","private":false,"internal":false,"owner":{"id":2,"login":"owner1","visibility":"public"},"permissions":{"admin":false,"push":true,"pull":true}},
"sender":{"id":5,"login":"outsider"},"is_pull":true}`
	var p IssueCommentPayload
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	if p.Action != "created" || p.Issue.Number != 3 || p.Comment.ID != 29 || p.Comment.User.Login != "outsider" ||
		p.Repository.ID != 1 || p.Repository.Permissions == nil || !p.Repository.Permissions.Push || p.Sender.ID != 5 || !p.IsPull || !p.Repository.Public() {
		t.Fatalf("payload = %+v", p)
	}
	var withoutPerms IssueCommentPayload
	if err := json.Unmarshal([]byte(`{"repository":{"id":1}}`), &withoutPerms); err != nil || withoutPerms.Repository.Permissions != nil {
		t.Fatalf("permissions = %v, err = %v", withoutPerms.Repository.Permissions, err)
	}
}

func TestEditIssueComment(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"comment returned", 200, `{"id":200,"body":"edited","user":{"id":8,"login":"claude-bot"}}`},
		{"no content", 204, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
				"PATCH /api/v1/repos/owner1/pub/issues/comments/200": reply(tt.status, tt.body),
			})
			if err := c.EditIssueComment(context.Background(), "owner1", "pub", 200, "edited"); err != nil {
				t.Fatal(err)
			}
			r := f.only()
			if r.body != `{"body":"edited"}` || r.ctype != "application/json" || r.auth != "token "+testToken {
				t.Fatalf("request = %+v", r)
			}
		})
	}
}

func TestEditIssueCommentOfOthersIsForbidden(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"PATCH /api/v1/repos/owner1/pub/issues/comments/27": reply(403, ""),
	})
	err := c.EditIssueComment(context.Background(), "owner1", "pub", 27, "x")
	var fe *Error
	if !errors.As(err, &fe) || fe.StatusCode != 403 {
		t.Fatalf("err = %v, want 403", err)
	}
}

func TestRemoveCommentReaction(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"DELETE /api/v1/repos/owner1/pub/issues/comments/29/reactions": reply(200, `[]`),
	})
	for range 2 {
		if err := c.RemoveCommentReaction(context.Background(), "owner1", "pub", 29, "eyes"); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 2 {
		t.Fatalf("requests = %+v", f.requests)
	}
	for _, r := range f.requests {
		if r.body != `{"content":"eyes"}` || r.auth != "token "+testToken {
			t.Fatalf("request = %+v", r)
		}
	}
}

func TestIssueDistinguishesPulls(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/issues/1": reply(200, `{"id":1,"number":1,"title":"greet: trim whitespace in names","body":"Trims whitespace.","user":{"id":3,"login":"maint"},"state":"open","html_url":"http://localhost:3300/owner1/pub/pulls/1","created_at":"2026-10-25T22:05:38Z","pull_request":{"merged":false,"merged_at":null,"draft":false,"html_url":"http://localhost:3300/owner1/pub/pulls/1"},"comments":26}`),
		"GET /api/v1/repos/owner1/pub/issues/3": reply(200, `{"id":3,"number":3,"title":"bug","body":"","user":{"id":5,"login":"outsider"},"state":"open","html_url":"http://localhost:3300/owner1/pub/issues/3","created_at":"2026-10-25T22:05:39Z","pull_request":null}`),
	})
	pull, err := c.Issue(context.Background(), "owner1", "pub", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := Issue{
		Number: 1, Title: "greet: trim whitespace in names", Body: "Trims whitespace.", User: User{ID: 3, Login: "maint"},
		HTMLURL: "http://localhost:3300/owner1/pub/pulls/1", CreatedAt: time.Date(2026, 10, 25, 22, 5, 38, 0, time.UTC), PullRequest: &struct{}{},
	}
	if !reflect.DeepEqual(pull, want) || !pull.IsPull() {
		t.Fatalf("issue = %+v, want %+v", pull, want)
	}
	issue, err := c.Issue(context.Background(), "owner1", "pub", 3)
	if err != nil || issue.IsPull() {
		t.Fatalf("issue = %+v, err = %v", issue, err)
	}
}

func TestIssueComments(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/issues/1/comments": reply(200, `[{"id":32,"html_url":"http://localhost:3300/owner1/pub/pulls/1#issuecomment-32","pull_request_url":"http://localhost:3300/owner1/pub/pulls/1","issue_url":"","user":{"id":3,"login":"maint"},"original_author":"","original_author_id":0,"body":"conversation comment","assets":[],"created_at":"2026-10-25T22:12:22Z","updated_at":"2026-10-25T22:12:22Z"}]`),
	})
	comments, err := c.IssueComments(context.Background(), "owner1", "pub", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []Comment{{ID: 32, Body: "conversation comment", User: User{ID: 3, Login: "maint"}, HTMLURL: "http://localhost:3300/owner1/pub/pulls/1#issuecomment-32", CreatedAt: time.Date(2026, 10, 25, 22, 12, 22, 0, time.UTC)}}
	if !reflect.DeepEqual(comments, want) {
		t.Fatalf("comments = %+v", comments)
	}
	if r := f.only(); r.auth != "token "+testToken || r.path != "/api/v1/repos/owner1/pub/issues/1/comments" {
		t.Fatalf("request = %+v", r)
	}
}

func TestPullRequest(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1": reply(200, `{"id":1,"url":"http://localhost:3300/owner1/pub/pulls/1","number":1,"user":{"id":3,"login":"maint"},"title":"greet: trim whitespace in names","body":"Trims whitespace.","state":"open","draft":false,"is_locked":false,"comments":26,"additions":7,"deletions":1,"changed_files":1,"html_url":"http://localhost:3300/owner1/pub/pulls/1","mergeable":true,"merged":false,"merge_base":"f8e7f86878182387efc4296dd30d4618c17c6a36","base":{"label":"main","ref":"main","sha":"f8e7f86878182387efc4296dd30d4618c17c6a36","repo_id":1,"repo":{"id":1,"full_name":"owner1/pub"}},"head":{"label":"feature/trim-name","ref":"feature/trim-name","sha":"604c7d08ed9e69729b643b30efafd24729e5629e","repo_id":1,"repo":{"id":1,"full_name":"owner1/pub"}},"created_at":"2026-10-25T22:05:38Z"}`),
	})
	pr, err := c.PullRequest(context.Background(), "owner1", "pub", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequest{
		Number: 1, Title: "greet: trim whitespace in names", Body: "Trims whitespace.", User: User{ID: 3, Login: "maint"}, State: "open",
		Mergeable: true, MergeBase: "f8e7f86878182387efc4296dd30d4618c17c6a36",
		Base:      Branch{Ref: "main", SHA: "f8e7f86878182387efc4296dd30d4618c17c6a36"},
		Head:      Branch{Ref: "feature/trim-name", SHA: "604c7d08ed9e69729b643b30efafd24729e5629e"},
		Additions: 7, Deletions: 1, ChangedFiles: 1,
	}
	if !reflect.DeepEqual(pr, want) {
		t.Fatalf("pr = %+v, want %+v", pr, want)
	}
}

func pagedFiles(total int, withCount bool) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if withCount {
			w.Header().Set("X-Total-Count", strconv.Itoa(total))
		}
		var files []string
		for i := (page-1)*limit + 1; i <= min(page*limit, total); i++ {
			files = append(files, fmt.Sprintf(`{"filename":"f%03d.go","status":"added","additions":%d,"deletions":0,"changes":%d}`, i, i, i))
		}
		if len(files) == 0 {
			_, _ = io.WriteString(w, "null")
			return
		}
		_, _ = io.WriteString(w, "["+strings.Join(files, ",")+"]")
	}
}

func TestPullRequestFilesPaginates(t *testing.T) {
	tests := []struct {
		name      string
		total     int
		withCount bool
		maxFiles  int
		want      int
		requests  int
	}{
		{"three pages", 107, true, 1000, 107, 3},
		{"exact page", 50, true, 1000, 50, 1},
		{"empty", 0, true, 1000, 0, 1},
		{"no total header stops on empty page", 50, false, 1000, 50, 2},
		{"stops at the limit", 6000, true, 120, 120, 3},
		{"limit on a page boundary", 6000, true, 100, 100, 2},
		{"more files than pages allow", 6000, true, 1000, 1000, 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /api/v1/repos/owner1/pub/pulls/9/files": pagedFiles(tt.total, tt.withCount),
			})
			files, err := c.PullRequestFiles(context.Background(), "owner1", "pub", 9, tt.maxFiles)
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != tt.want {
				t.Fatalf("got %d files, want %d", len(files), tt.want)
			}
			if tt.want > 0 && (files[tt.want-1] != ChangedFile{Filename: fmt.Sprintf("f%03d.go", tt.want), Status: "added", Additions: int64(tt.want)}) {
				t.Fatalf("last file = %+v", files[tt.want-1])
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.requests) != tt.requests {
				t.Fatalf("requests = %d, want %d", len(f.requests), tt.requests)
			}
		})
	}
}

func TestListGivesUpOnEndlessPages(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/9/reviews": reply(200, `[{"id":1}]`),
	})
	if _, err := c.PullReviews(context.Background(), "owner1", "pub", 9); err == nil || !strings.Contains(err.Error(), "more than 100 pages") {
		t.Fatalf("err = %v", err)
	}
}

func TestPullReviewsAndComments(t *testing.T) {
	var queries []string
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.RawQuery)
			w.Header().Set("X-Total-Count", "2")
			_, _ = io.WriteString(w, `[{"id":1,"user":{"id":2,"login":"owner1","email":"owner1@fcbot.test"},"team":null,"state":"COMMENT","body":"Looks good overall.","commit_id":"604c7d08","stale":false,"official":false,"dismissed":false,"comments_count":1,"submitted_at":"2026-10-25T22:05:40Z","updated_at":"2026-10-25T22:05:40Z","html_url":"http://localhost:3300/owner1/pub/pulls/1#issuecomment-7","pull_request_url":"http://localhost:3300/owner1/pub/pulls/1"},
{"id":5,"user":{"id":4,"login":"reader"},"state":"APPROVED","body":"","commit_id":"604c7d08","stale":true,"official":true,"dismissed":true,"comments_count":0,"submitted_at":"2026-10-25T22:13:23Z","html_url":"http://localhost:3300/owner1/pub/pulls/1#issuecomment-38"}]`)
		},
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews/1/comments": reply(200, `[{"id":6,"body":"Should an empty name really map to world?","user":{"id":2,"login":"owner1"},"resolver":null,"pull_request_review_id":1,"created_at":"2026-10-25T22:05:40Z","updated_at":"2026-10-25T22:05:40Z","path":"internal/greet/greet.go","commit_id":"604c7d08","original_commit_id":"","diff_hunk":"@@ -4,1 +4,4 @@","position":7,"original_position":0,"extra_lines_count":0,"html_url":"http://localhost:3300/owner1/pub/pulls/1#issuecomment-6","pull_request_url":"http://localhost:3300/owner1/pub/pulls/1"}]`),
	})
	reviews, err := c.PullReviews(context.Background(), "owner1", "pub", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 1 || queries[0] != "limit=50&page=1" {
		t.Fatalf("queries = %q", queries)
	}
	wantReviews := []Review{
		{ID: 1, User: User{ID: 2, Login: "owner1"}, State: "COMMENT", Body: "Looks good overall.", CommitID: "604c7d08", CommentsCount: 1, SubmittedAt: time.Date(2026, 10, 25, 22, 5, 40, 0, time.UTC), HTMLURL: "http://localhost:3300/owner1/pub/pulls/1#issuecomment-7"},
		{ID: 5, User: User{ID: 4, Login: "reader"}, State: "APPROVED", CommitID: "604c7d08", Official: true, Dismissed: true, SubmittedAt: time.Date(2026, 10, 25, 22, 13, 23, 0, time.UTC), HTMLURL: "http://localhost:3300/owner1/pub/pulls/1#issuecomment-38"},
	}
	if !reflect.DeepEqual(reviews, wantReviews) {
		t.Fatalf("reviews = %+v", reviews)
	}
	comments, err := c.PullReviewComments(context.Background(), "owner1", "pub", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantComments := []ReviewComment{{ID: 6, Body: "Should an empty name really map to world?", User: User{ID: 2, Login: "owner1"}, Path: "internal/greet/greet.go", CommitID: "604c7d08", DiffHunk: "@@ -4,1 +4,4 @@", Position: 7, CreatedAt: time.Date(2026, 10, 25, 22, 5, 40, 0, time.UTC), HTMLURL: "http://localhost:3300/owner1/pub/pulls/1#issuecomment-6"}}
	if !reflect.DeepEqual(comments, wantComments) {
		t.Fatalf("comments = %+v", comments)
	}
}

func TestPullRequestCommits(t *testing.T) {
	var queries []string
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/m8rev/pulls/1/commits": func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.RawQuery)
			w.Header().Set("X-Total-Count", "3")
			if r.URL.Query().Get("page") != "1" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"url":"http://localhost:3300/api/v1/repos/owner1/m8rev/git/commits/68f2b82f251fd55088a04645046bc19d681a7877","sha":"68f2b82f251fd55088a04645046bc19d681a7877","created":"2026-10-27T10:40:48Z","commit":{"author":{"name":"owner1","email":"owner1@fcbot.test","date":"2026-10-27T10:40:48Z"},"message":"Change app and config\n"},"author":{"id":2,"login":"owner1","email":"owner1@fcbot.test"},"parents":[{"sha":"2c40ac9bd8"}],"files":null},
{"sha":"2c40ac9bd8","commit":{"author":{"name":"owner1"},"message":"fixup! Add new.go\n"},"author":null,"parents":[{"sha":"0baa28b337"}]},
{"sha":"0baa28b337","commit":{"author":{"name":"Someone"},"message":"Add new.go\n\nLonger body explaining the change.\n"},"author":{"id":2,"login":"owner1"},"parents":[{"sha":"6e9df4db96"},{"sha":"aaaa"}]}]`)
		},
	})
	commits, total, err := c.PullRequestCommits(context.Background(), "owner1", "m8rev", 1, 250)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(commits) != 3 || len(queries) != 1 || queries[0] != "files=false&limit=50&page=1&verification=false" {
		t.Fatalf("total = %d, commits = %d, queries = %q", total, len(commits), queries)
	}
	want := Commit{SHA: "0baa28b337", Commit: CommitDetails{Message: "Add new.go\n\nLonger body explaining the change.\n", Author: CommitPerson{Name: "Someone"}}, Author: &User{ID: 2, Login: "owner1"}, Parents: []Parent{{SHA: "6e9df4db96"}, {SHA: "aaaa"}}}
	if !reflect.DeepEqual(commits[2], want) || commits[1].Author != nil {
		t.Fatalf("commits = %+v", commits)
	}
}

func TestPullRequestCommitsReportsTheTotalPastTheCap(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/commits": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Total-Count", "400")
			var commits []string
			for range 50 {
				commits = append(commits, `{"sha":"x","commit":{"message":"m"}}`)
			}
			_, _ = io.WriteString(w, "["+strings.Join(commits, ",")+"]")
		},
	})
	commits, total, err := c.PullRequestCommits(context.Background(), "owner1", "pub", 1, 120)
	if err != nil || len(commits) != 120 || total != 400 {
		t.Fatalf("commits = %d, total = %d, err = %v", len(commits), total, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 3 {
		t.Fatalf("requests = %d, want 3 pages for 120 commits", len(f.requests))
	}
}

var reviewer = User{ID: 8, Login: "claude-bot"}

func TestCreateCommentReviewDiscardsItsPendingDraftsFirst(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/m8rev/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Total-Count", "4")
			_, _ = io.WriteString(w, `[{"id":17,"user":{"id":8,"login":"claude-bot"},"state":"COMMENT","comments_count":5},{"id":21,"user":{"id":3,"login":"maint"},"state":"PENDING","comments_count":2},{"id":22,"user":null,"state":"REQUEST_REVIEW"},{"id":23,"user":{"id":8,"login":"claude-bot"},"state":"PENDING","comments_count":1}]`)
		},
		"DELETE /api/v1/repos/owner1/m8rev/pulls/1/reviews/21": reply(204, ""),
		"DELETE /api/v1/repos/owner1/m8rev/pulls/1/reviews/23": reply(204, ""),
		"POST /api/v1/repos/owner1/m8rev/pulls/1/reviews":      reply(200, `{"id":30,"user":{"id":8,"login":"claude-bot"},"state":"COMMENT","body":"@owner1","commit_id":"68f2b82f","comments_count":1,"html_url":"http://localhost:3300/owner1/m8rev/pulls/1#issuecomment-400"}`),
	})
	review, newest, err := c.CreateCommentReview(context.Background(), "owner1", "m8rev", 1, reviewer, NewReview{
		CommitID: "68f2b82f",
		Body:     "@owner1",
		Comments: []LineComment{{Path: "app.go", Line: 61, ExtraLines: 1, Body: "Drop it."}, {Path: "new.go", Line: 12, Body: "Rename."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if review.ID != 30 || review.State != "COMMENT" || review.CommitID != "68f2b82f" || newest != 23 {
		t.Fatalf("review = %+v, newest earlier review = %d, want 23", review, newest)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []string
	for _, r := range f.requests {
		calls = append(calls, r.method+" "+r.path)
	}
	want := []string{"GET /api/v1/repos/owner1/m8rev/pulls/1/reviews", "DELETE /api/v1/repos/owner1/m8rev/pulls/1/reviews/23", "POST /api/v1/repos/owner1/m8rev/pulls/1/reviews"}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
	post := f.requests[2]
	wantBody := `{"event":"COMMENT","commit_id":"68f2b82f","body":"@owner1","comments":[{"path":"app.go","new_position":61,"extra_lines_count":1,"body":"Drop it."},{"path":"new.go","new_position":12,"body":"Rename."}]}`
	if post.body != wantBody || post.ctype != "application/json" {
		t.Fatalf("POST body = %s (%s), want %s", post.body, post.ctype, wantBody)
	}
}

func TestCreateCommentReviewWithoutInlineComments(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews":  reply(200, `null`),
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": reply(200, `{"id":31,"state":"COMMENT"}`),
	})
	if _, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{CommitID: "604c7d08", Body: "@owner1\n\nNo issues found."}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if body := f.requests[len(f.requests)-1].body; body != `{"event":"COMMENT","commit_id":"604c7d08","body":"@owner1\n\nNo issues found."}` {
		t.Fatalf("POST body = %s", body)
	}
}

func TestCreateCommentReviewStopsWhenDraftsCannotBeDiscarded(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Total-Count", "1")
			_, _ = io.WriteString(w, `[{"id":23,"user":{"id":8,"login":"claude-bot"},"state":"PENDING"}]`)
		},
		"DELETE /api/v1/repos/owner1/pub/pulls/1/reviews/23": reply(500, `{"message":"boom"}`),
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews":      reply(200, `{"id":31}`),
	})
	_, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{Body: "x"})
	if err == nil || !strings.HasPrefix(err.Error(), "discard pending review: forgejo DELETE") {
		t.Fatalf("err = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.requests[len(f.requests)-1]; last.method == http.MethodPost {
		t.Fatal("posted a review although a pending draft could not be discarded")
	}
}

func TestCreateCommentReviewReportsTheNewestEarlierReviewWhenThePostFails(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Total-Count", "2")
			_, _ = io.WriteString(w, `[{"id":40,"user":{"id":8,"login":"claude-bot"},"state":"COMMENT"},{"id":12,"user":{"id":3,"login":"maint"},"state":"APPROVED"}]`)
		},
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": reply(500, `{"message":"boom"}`),
	})
	_, newest, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{Body: "x"})
	if err == nil || newest != 40 {
		t.Fatalf("newest earlier review = %d, err = %v, want 40 and the failed post", newest, err)
	}
}

func TestCreateCommentReviewStopsWhenTheReviewsCannotBeListed(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews":  reply(500, `{"message":"boom"}`),
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": reply(200, `{"id":31}`),
	})
	_, newest, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{Body: "x"})
	if err == nil || !strings.HasPrefix(err.Error(), "list reviews: forgejo GET") || newest != 0 {
		t.Fatalf("newest earlier review = %d, err = %v", newest, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 1 {
		t.Fatalf("requests = %d, want only the failed listing", len(f.requests))
	}
}

func TestCreateCommentReviewSerializesPosts(t *testing.T) {
	var inFlight, most int
	var mu sync.Mutex
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			_, _ = io.WriteString(w, `[]`)
		},
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			inFlight--
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
		},
	})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{Body: "x"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if most != 1 {
		t.Fatalf("%d review posts overlapped, want them serialized so one post cannot discard or absorb another's draft", most)
	}
}

func TestCreateCommentReviewWaitsOnlyForPostsToTheSamePullRequest(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": reply(200, `[]`),
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-release
			_, _ = io.WriteString(w, `{"id":1}`)
		},
		"GET /api/v1/repos/owner1/pub/pulls/2/reviews":  reply(200, `[]`),
		"POST /api/v1/repos/owner1/pub/pulls/2/reviews": reply(200, `{"id":2}`),
	})
	t.Cleanup(unblock)
	slow := make(chan error, 1)
	go func() {
		_, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, reviewer, NewReview{Body: "slow"})
		slow <- err
	}()
	<-entered
	if review, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 2, reviewer, NewReview{Body: "other"}); err != nil || review.ID != 2 {
		t.Fatalf("post to another pull request = %+v, %v, want it posted while the first post is in flight", review, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := c.CreateCommentReview(ctx, "owner1", "pub", 1, reviewer, NewReview{Body: "late"}); !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "wait for the previous review post on this pull request: ") {
		t.Fatalf("err = %v, want the waiter to give up when its context ends", err)
	}
	unblock()
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	c.reviewing.mu.Lock()
	defer c.reviewing.mu.Unlock()
	if len(c.reviewing.slots) != 0 {
		t.Fatalf("%d lock slots left after every post ended", len(c.reviewing.slots))
	}
}

func TestCreateCommentReviewKeepsDraftsOfUnknownReviewers(t *testing.T) {
	f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/repos/owner1/pub/pulls/1/reviews": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Total-Count", "2")
			_, _ = io.WriteString(w, `[{"id":21,"user":null,"state":"PENDING"},{"id":22,"user":{"id":0,"login":"ghost"},"state":"PENDING"}]`)
		},
		"POST /api/v1/repos/owner1/pub/pulls/1/reviews": reply(200, `{"id":31}`),
	})
	if _, _, err := c.CreateCommentReview(context.Background(), "owner1", "pub", 1, User{}, NewReview{Body: "x"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r.method == http.MethodDelete {
			t.Fatalf("deleted %s without knowing the reviewer", r.path)
		}
	}
}

func TestReviewOwnershipAndPublication(t *testing.T) {
	posted := NewReview{CommitID: "604c7d08", Body: "@maint"}
	tests := []struct {
		name      string
		review    Review
		by        bool
		publishes bool
	}{
		{"own submitted review", Review{User: reviewer, State: "COMMENT", CommitID: "604c7d08", Body: "@maint"}, true, true},
		{"own draft", Review{User: reviewer, State: "PENDING", CommitID: "604c7d08", Body: "@maint"}, true, false},
		{"another commit", Review{User: reviewer, State: "COMMENT", CommitID: "0000000", Body: "@maint"}, true, false},
		{"another body", Review{User: reviewer, State: "COMMENT", CommitID: "604c7d08", Body: "@maint "}, true, false},
		{"another reviewer", Review{User: User{ID: 3, Login: "maint"}, State: "COMMENT", CommitID: "604c7d08", Body: "@maint"}, false, true},
	}
	for _, tt := range tests {
		if by, publishes := tt.review.By(reviewer), tt.review.Publishes(posted); by != tt.by || publishes != tt.publishes {
			t.Errorf("%s: by %v, publishes %v", tt.name, by, publishes)
		}
	}
	if (Review{}).By(User{}) {
		t.Error("a review without a user counts as by an unknown reviewer")
	}
}

func TestReviewStates(t *testing.T) {
	tests := []struct {
		state     string
		pending   bool
		submitted bool
	}{
		{"COMMENT", false, true},
		{"APPROVED", false, true},
		{"REQUEST_CHANGES", false, true},
		{"PENDING", true, false},
		{"REQUEST_REVIEW", false, false},
	}
	for _, tt := range tests {
		if r := (Review{State: tt.state}); r.pending() != tt.pending || r.Submitted() != tt.submitted {
			t.Errorf("%s: pending %v, submitted %v", tt.state, r.pending(), r.Submitted())
		}
	}
}

func TestCanReview(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
		err    bool
	}{
		{"scope present", 404, `{"message":"The target couldn't be found.","url":"http://localhost:3300/api/swagger","errors":[]}`, true, false},
		{"scope missing", 403, `{"message":"token does not have at least one of required scope(s): [write:repository]","url":"http://localhost:3300/api/swagger"}`, false, false},
		{"server error", 500, `{"message":"boom"}`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /api/v1/repos/claude-bot/forgejo-claude-scope-probe/pulls/0/reviews": reply(tt.status, tt.body),
			})
			got, err := c.CanReview(context.Background(), "claude-bot")
			if got != tt.want || (err != nil) != tt.err {
				t.Fatalf("CanReview = %v, %v", got, err)
			}
			if r := f.only(); r.body != `{}` || r.auth != "token "+testToken {
				t.Fatalf("probe request = %+v", r)
			}
		})
	}
}
