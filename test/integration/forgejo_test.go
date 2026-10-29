//go:build integration

package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	forgejoImage    = "codeberg.org/forgejo/forgejo:17.0.0-rootless"
	containerLife   = "1800"
	password        = "integration-Passw0rd-2026"
	publicRoot      = "http://forgejo.test/"
	startupDeadline = 2 * time.Minute
)

type forgejo struct {
	name string
	url  string
}

type api struct {
	t    *testing.T
	base string
	auth func(*http.Request)
}

type user struct {
	Login string `json:"login"`
}

type repository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User user   `json:"user"`
}

type pullRequest struct {
	Number    int64  `json:"number"`
	MergeBase string `json:"merge_base"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		SHA string `json:"sha"`
	} `json:"base"`
}

type reaction struct {
	Content string `json:"content"`
	User    user   `json:"user"`
}

type review struct {
	ID            int64  `json:"id"`
	User          user   `json:"user"`
	State         string `json:"state"`
	Body          string `json:"body"`
	CommitID      string `json:"commit_id"`
	CommentsCount int64  `json:"comments_count"`
}

type reviewComment struct {
	ID         int64  `json:"id"`
	Path       string `json:"path"`
	Position   int64  `json:"position"`
	ExtraLines int64  `json:"extra_lines_count"`
	Body       string `json:"body"`
	User       user   `json:"user"`
}

func requireDocker(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	if out, err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").CombinedOutput(); err != nil {
		t.Skipf("docker is unavailable: %s", strings.TrimSpace(string(out)))
	}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		var stderr []byte
		if errors.As(err, &exit) {
			stderr = exit.Stderr
		}
		t.Fatalf("docker %s: %v: %s", args[0], err, bytes.TrimSpace(stderr))
	}
	return strings.TrimSpace(string(out))
}

func dockerDesktop(t *testing.T) bool {
	t.Helper()
	return strings.Contains(docker(t, "info", "--format", "{{.OperatingSystem}}"), "Docker Desktop")
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func forgejoSettings() []string {
	return []string{
		"FORGEJO__database__DB_TYPE=sqlite3",
		"FORGEJO__security__INSTALL_LOCK=true",
		"FORGEJO__server__ROOT_URL=" + publicRoot,
		"FORGEJO__server__DISABLE_SSH=true",
		"FORGEJO__server__START_SSH_SERVER=false",
		"FORGEJO__server__OFFLINE_MODE=true",
		"FORGEJO__server__LFS_START_SERVER=false",
		"FORGEJO__service__DISABLE_REGISTRATION=true",
		"FORGEJO__mailer__ENABLED=false",
		"FORGEJO__actions__ENABLED=false",
		"FORGEJO__repository__DEFAULT_BRANCH=main",
		"FORGEJO__webhook__ALLOWED_HOST_LIST=host.docker.internal",
		"FORGEJO__webhook__DELIVER_TIMEOUT=10",
		"FORGEJO__cron_0X2E_update_checker__ENABLED=false",
		"FORGEJO__log__LEVEL=Warn",
	}
}

func startForgejo(t *testing.T) forgejo {
	t.Helper()
	name := "forgejo-claude-it-" + randomHex(t, 4)
	t.Cleanup(func() { removeContainer(t, name) })
	args := []string{
		"run", "--detach", "--rm", "--name", name, "--read-only",
		"--publish", "127.0.0.1::3000",
		"--add-host", "host.docker.internal:host-gateway",
		"--tmpfs", "/var/lib/gitea:rw,uid=1000,gid=1000,size=512m",
		"--tmpfs", "/tmp/gitea:rw,uid=1000,gid=1000,size=256m",
		"--log-opt", "max-size=1m", "--log-opt", "max-file=1",
		"--entrypoint", "/usr/bin/timeout",
	}
	for _, setting := range forgejoSettings() {
		args = append(args, "--env", setting)
	}
	args = append(args, forgejoImage, containerLife, "/usr/bin/dumb-init", "--", "/usr/local/bin/docker-entrypoint.sh")
	docker(t, args...)
	address, _, _ := strings.Cut(docker(t, "port", name, "3000/tcp"), "\n")
	f := forgejo{name: name, url: "http://" + address}
	f.waitForAPI(t)
	return f
}

func removeContainer(t *testing.T, name string) {
	if t.Failed() {
		if logs, err := exec.Command("docker", "logs", "--tail", "40", name).CombinedOutput(); err == nil {
			t.Logf("last Forgejo logs:\n%s", logs)
		}
	}
	out, err := exec.Command("docker", "rm", "--force", name).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		t.Errorf("remove container %s: %v: %s", name, err, out)
	}
}

func (f forgejo) waitForAPI(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(startupDeadline)
	for {
		resp, err := http.Get(f.url + "/api/v1/version")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Forgejo did not answer within %v: %v", startupDeadline, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (f forgejo) cli(t *testing.T, args ...string) string {
	t.Helper()
	return docker(t, append([]string{"exec", f.name, "forgejo"}, args...)...)
}

func (f forgejo) withToken(t *testing.T, token string) api {
	return api{t: t, base: f.url + "/api/v1", auth: func(r *http.Request) { r.Header.Set("Authorization", "token "+token) }}
}

func (f forgejo) withPassword(t *testing.T, login string) api {
	return api{t: t, base: f.url + "/api/v1", auth: func(r *http.Request) { r.SetBasicAuth(login, password) }}
}

func (f forgejo) createAdmin(t *testing.T) api {
	t.Helper()
	f.cli(t, "admin", "user", "create", "--admin", "--username", "siteadmin", "--password", password, "--email", "siteadmin@forgejo.test", "--must-change-password=false")
	token := f.cli(t, "admin", "user", "generate-access-token", "--username", "siteadmin", "--token-name", "integration", "--scopes", "all", "--raw")
	return f.withToken(t, token)
}

func (a api) createUser(login string) {
	a.t.Helper()
	a.must(http.MethodPost, "/admin/users", map[string]any{
		"username":             login,
		"email":                login + "@forgejo.test",
		"password":             password,
		"must_change_password": false,
		"send_notify":          false,
		"visibility":           "public",
	}, nil)
}

func (f forgejo) createToken(t *testing.T, login string, scopes ...string) string {
	t.Helper()
	var token struct {
		SHA1   string   `json:"sha1"`
		Scopes []string `json:"scopes"`
	}
	f.withPassword(t, login).must(http.MethodPost, "/users/"+login+"/tokens", map[string]any{"name": "integration", "scopes": scopes}, &token)
	if token.SHA1 == "" || len(token.Scopes) != len(scopes) {
		t.Fatalf("token for %s has scopes %q, want %q", login, token.Scopes, scopes)
	}
	return token.SHA1
}

func (a api) do(method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, a.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	a.auth(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(data))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: decode: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func (a api) must(method, path string, in, out any) {
	a.t.Helper()
	if _, err := a.do(method, path, in, out); err != nil {
		a.t.Fatal(err)
	}
}

func (a api) status(method, path string) int {
	a.t.Helper()
	status, err := a.do(method, path, nil, nil)
	if status == 0 {
		a.t.Fatal(err)
	}
	return status
}

func (a api) createOrganization(name string) {
	a.t.Helper()
	a.must(http.MethodPost, "/orgs", map[string]any{"username": name, "visibility": "public"}, nil)
}

func (a api) createRepository(owner, name string, private bool) repository {
	a.t.Helper()
	path := "/orgs/" + owner + "/repos"
	if owner == "" {
		path = "/user/repos"
	}
	var r repository
	a.must(http.MethodPost, path, map[string]any{"name": name, "private": private, "auto_init": true, "default_branch": "main", "readme": "Default"}, &r)
	if r.ID == 0 || r.Private != private {
		a.t.Fatalf("created repository %+v, want private = %v", r, private)
	}
	return r
}

func (a api) addCollaborator(r repository, login, permission string) {
	a.t.Helper()
	a.must(http.MethodPut, "/repos/"+r.FullName+"/collaborators/"+login, map[string]string{"permission": permission}, nil)
}

func (a api) addWebhook(hooks, url, secret string) {
	a.t.Helper()
	a.must(http.MethodPost, hooks, map[string]any{
		"type":   "forgejo",
		"active": true,
		"events": []string{"issue_comment", "pull_request_comment"},
		"config": map[string]string{"url": url, "content_type": "json", "secret": secret},
	}, nil)
}

func (a api) commitFiles(r repository, branch string, files map[string]string) {
	a.t.Helper()
	var changes []map[string]string
	for path, content := range files {
		changes = append(changes, map[string]string{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString([]byte(content))})
	}
	a.must(http.MethodPost, "/repos/"+r.FullName+"/contents", map[string]any{"files": changes, "message": "Add generated helpers", "branch": "main", "new_branch": branch}, nil)
}

func (a api) commitOnMain(r repository, path, content string) {
	a.t.Helper()
	a.must(http.MethodPost, "/repos/"+r.FullName+"/contents", map[string]any{
		"files":   []map[string]string{{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString([]byte(content))}},
		"message": "Advance main",
		"branch":  "main",
	}, nil)
}

func (a api) pullRequest(r repository, number int64) pullRequest {
	a.t.Helper()
	var pr pullRequest
	a.must(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", r.FullName, number), nil, &pr)
	return pr
}

func (a api) reviews(r repository, number int64) ([]review, error) {
	var reviews []review
	_, err := a.do(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews", r.FullName, number), nil, &reviews)
	return reviews, err
}

func (a api) reviewComments(r repository, number, reviewID int64) []reviewComment {
	a.t.Helper()
	var comments []reviewComment
	a.must(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments", r.FullName, number, reviewID), nil, &comments)
	return comments
}

func (a api) openPull(r repository, branch, title string) pullRequest {
	a.t.Helper()
	var pr pullRequest
	a.must(http.MethodPost, "/repos/"+r.FullName+"/pulls", map[string]any{"head": branch, "base": "main", "title": title, "body": "Generated helpers for every package."}, &pr)
	if pr.Number == 0 || pr.Head.SHA == "" {
		a.t.Fatalf("opened pull request %+v", pr)
	}
	return pr
}

func (a api) openIssue(r repository, title string) int64 {
	a.t.Helper()
	var issue struct {
		Number int64 `json:"number"`
	}
	a.must(http.MethodPost, "/repos/"+r.FullName+"/issues", map[string]any{"title": title, "body": "Please look at this."}, &issue)
	return issue.Number
}

func (a api) postComment(r repository, issue int64, body string) comment {
	a.t.Helper()
	var c comment
	a.must(http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", r.FullName, issue), map[string]string{"body": body}, &c)
	return c
}

func (a api) comments(r repository, issue int64) ([]comment, error) {
	var comments []comment
	_, err := a.do(http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments", r.FullName, issue), nil, &comments)
	return comments, err
}

func (a api) reactions(r repository, commentID int64) []reaction {
	a.t.Helper()
	var reactions []reaction
	a.must(http.MethodGet, fmt.Sprintf("/repos/%s/issues/comments/%d/reactions", r.FullName, commentID), nil, &reactions)
	return reactions
}
