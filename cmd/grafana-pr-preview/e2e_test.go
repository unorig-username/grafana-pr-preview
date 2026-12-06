package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unorig-username/grafana-pr-preview/internal/preview"
)

// TestEndToEnd runs the CLI against a real Grafana and a fake GitHub. It
// needs GRAFANA_TEST_URL (and GRAFANA_TEST_ADMIN, default admin:admin):
//
//	docker run -d -p 3300:3000 -e GF_SECURITY_ADMIN_PASSWORD=admin grafana/grafana:13.3.1
//	GRAFANA_TEST_URL=http://localhost:3300 go test ./...
func TestEndToEnd(t *testing.T) {
	grafana := os.Getenv("GRAFANA_TEST_URL")
	if grafana == "" {
		t.Skip("GRAFANA_TEST_URL is not set")
	}
	admin := &grafanaAdmin{url: strings.TrimRight(grafana, "/"), userpass: envOr("GRAFANA_TEST_ADMIN", "admin:admin"), t: t}
	token := admin.setup()

	repo := fmt.Sprintf("acme/e2e-%d", time.Now().UnixNano())
	gh := &fakeGitHub{prs: map[int]map[string]any{}, files: map[int][]string{}, comments: map[int][]map[string]any{}}
	srv := httptest.NewServer(gh.handler())
	defer srv.Close()
	env := map[string]string{
		"GRAFANA_URL": grafana, "GRAFANA_TOKEN": token,
		"GITHUB_TOKEN": "fake", "GITHUB_REPOSITORY": repo, "GITHUB_API_URL": srv.URL,
	}
	t.Chdir("../../testdata/repo")
	cli := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, func(k string) string { return env[k] }, &out, &errb, time.Now)
		return code, out.String() + errb.String()
	}
	key := preview.RepoKey(repo)
	folder := func(pr int) string { return preview.FolderUID(key, pr) }
	uid := func(pr int, orig string) string { return preview.UID(key, pr, orig) }

	all := []string{"dashboards/checkout.json", "dashboards/payments-export.json", "alerting/checkout-slo.yaml", "package.json", "README.md"}
	gh.setPR(7, "open", false, time.Now(), all...)

	t.Run("deploy creates the folder, dashboards and paused rules, and comments", func(t *testing.T) {
		if code, out := cli("deploy", "--pr", "7"); code != 0 {
			t.Fatalf("deploy = %d\n%s", code, out)
		}
		var f struct{ ParentUID string }
		admin.get("/api/folders/"+folder(7), &f)
		if f.ParentUID != "pr-previews" {
			t.Errorf("folder parent = %q", f.ParentUID)
		}
		var d struct {
			Dashboard map[string]any
			Meta      struct{ FolderUID string }
		}
		admin.get("/api/dashboards/uid/"+uid(7, "checkout"), &d)
		if d.Dashboard["title"] != "[PR #7] Checkout" || d.Meta.FolderUID != folder(7) {
			t.Errorf("dashboard = %v in %q", d.Dashboard["title"], d.Meta.FolderUID)
		}
		r := admin.rule(uid(7, "checkout-burn"))
		if r["isPaused"] != true || r["notification_settings"] != nil {
			t.Errorf("rule paused = %v, routing = %v", r["isPaused"], r["notification_settings"])
		}
		if c := gh.comment(t, 7); !strings.Contains(c, "[\\[PR #7\\] Checkout](") || !strings.Contains(c, "are paused") {
			t.Errorf("comment:\n%s", c)
		}
	})

	t.Run("redeploy replaces the preview and updates the same comment", func(t *testing.T) {
		gh.setPR(7, "open", false, time.Now(), "alerting/checkout-slo.yaml")
		if code, out := cli("deploy", "--pr", "7", "--contact-point", "preview-sink"); code != 0 {
			t.Fatalf("deploy = %d\n%s", code, out)
		}
		if s := admin.status("/api/dashboards/uid/" + uid(7, "checkout")); s != http.StatusNotFound {
			t.Errorf("dashboard dropped from the PR still there: %d", s)
		}
		r := admin.rule(uid(7, "checkout-burn"))
		if ns, _ := r["notification_settings"].(map[string]any); ns["receiver"] != "preview-sink" || r["isPaused"] == true {
			t.Errorf("rule routing = %v, paused = %v", r["notification_settings"], r["isPaused"])
		}
		if r := admin.rule(uid(7, "checkout-requests-rate")); r["isPaused"] != true {
			t.Error("recording rule isn't paused")
		}
		if n := len(gh.comments[7]); n != 1 {
			t.Errorf("%d comments, want 1", n)
		}
		if c := gh.comment(t, 7); strings.Contains(c, "Checkout](") || !strings.Contains(c, "`preview-sink` contact point") {
			t.Errorf("comment:\n%s", c)
		}
	})

	t.Run("a PR that stops touching Grafana files loses its preview", func(t *testing.T) {
		gh.setPR(7, "open", false, time.Now(), "package.json")
		if code, out := cli("deploy", "--pr", "7"); code != 0 {
			t.Fatalf("deploy = %d\n%s", code, out)
		}
		if admin.hasFolder(folder(7)) {
			t.Error("folder still there")
		}
		if c := gh.comment(t, 7); !strings.Contains(c, "no longer changes") {
			t.Errorf("comment:\n%s", c)
		}
	})

	t.Run("destroy after merge", func(t *testing.T) {
		gh.setPR(7, "open", false, time.Now(), all...)
		if code, out := cli("deploy", "--pr", "7"); code != 0 {
			t.Fatalf("deploy = %d\n%s", code, out)
		}
		gh.setPR(7, "closed", true, time.Now(), all...)
		if code, out := cli("destroy", "--pr", "7"); code != 0 {
			t.Fatalf("destroy = %d\n%s", code, out)
		}
		if admin.hasFolder(folder(7)) {
			t.Error("folder still there")
		}
		if admin.status("/api/v1/provisioning/alert-rules/"+uid(7, "checkout-burn")) != http.StatusNotFound {
			t.Error("rule still there")
		}
		if c := gh.comment(t, 7); !strings.Contains(c, "merged") {
			t.Errorf("comment:\n%s", c)
		}
		if code, out := cli("destroy", "--pr", "7"); code != 0 || !strings.Contains(out, "No preview") {
			t.Errorf("second destroy = %d\n%s", code, out)
		}
	})

	t.Run("a dashboard Grafana refuses fails the run but not the rest", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "untitled.json")
		if err := os.WriteFile(bad, []byte(`{"uid":"untitled","panels":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		gh.setPR(12, "open", false, time.Now())
		code, out := cli("deploy", "--pr", "12", bad, "dashboards/checkout.json")
		if code != 1 || !strings.Contains(out, "FAILED") || !strings.Contains(out, "missing required title") {
			t.Errorf("deploy = %d\n%s", code, out)
		}
		if admin.status("/api/dashboards/uid/"+uid(12, "checkout")) != http.StatusOK {
			t.Error("the good dashboard wasn't deployed")
		}
		_, _ = cli("destroy", "--pr", "12")
	})

	t.Run("reap removes closed and idle PRs, and keeps what it can't vouch for", func(t *testing.T) {
		for _, n := range []int{8, 9, 10, 11} {
			gh.setPR(n, "open", false, time.Now())
			if code, out := cli("deploy", "--pr", strconv.Itoa(n), "alerting/checkout-slo.yaml"); code != 0 {
				t.Fatalf("deploy %d = %d\n%s", n, code, out)
			}
		}
		gh.setPR(8, "open", false, time.Now().Add(-10*24*time.Hour))
		gh.setPR(9, "closed", false, time.Now())
		gh.deletePR(11) // what a token without access to the repository sees
		// Another repository whose key collides with ours.
		admin.do(http.MethodPost, "/api/folders", map[string]any{"uid": folder(13), "title": "other/repo #13: theirs", "parentUid": "pr-previews"}, nil)
		gh.setPR(13, "closed", true, time.Now())

		code, out := cli("reap", "--stale-days", "7")
		if code != 2 || !strings.Contains(out, "Removed 2 of 4 previews") || !strings.Contains(out, "can the token read") || !strings.Contains(out, "another repository's preview") {
			t.Fatalf("reap = %d\n%s", code, out)
		}
		if code, out := cli("destroy", "--pr", "13"); code != 2 || !strings.Contains(out, "leaving it alone") {
			t.Errorf("destroy of another repo's folder = %d\n%s", code, out)
		}
		for n, want := range map[int]bool{8: false, 9: false, 10: true, 11: true, 13: true} {
			if got := admin.hasFolder(folder(n)); got != want {
				t.Errorf("PR %d preview exists = %v, want %v", n, got, want)
			}
		}
		if c := gh.comment(t, 8); !strings.Contains(c, "no activity for 7 days") {
			t.Errorf("PR 8 comment:\n%s", c)
		}
		if c := gh.comment(t, 9); !strings.Contains(c, "was closed") {
			t.Errorf("PR 9 comment:\n%s", c)
		}
		for _, n := range []string{"10", "11"} {
			if code, out := cli("destroy", "--pr", n); code != 0 {
				t.Errorf("destroy %s = %d\n%s", n, code, out)
			}
		}
		admin.do(http.MethodDelete, "/api/folders/"+folder(13)+"?forceDeleteRules=true", nil, nil)
	})
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// grafanaAdmin sets Grafana up and inspects it with the admin login.
type grafanaAdmin struct {
	url, userpass string
	t             *testing.T
}

func (a *grafanaAdmin) do(method, path string, body, out any) int {
	a.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, a.url+path, bytes.NewReader(b))
	user, pass, _ := strings.Cut(a.userpass, ":")
	req.SetBasicAuth(user, pass)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			a.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func (a *grafanaAdmin) get(path string, out any) {
	a.t.Helper()
	if s := a.do(http.MethodGet, path, nil, out); s != http.StatusOK {
		a.t.Fatalf("GET %s: %d", path, s)
	}
}

func (a *grafanaAdmin) status(path string) int { return a.do(http.MethodGet, path, nil, nil) }

func (a *grafanaAdmin) rule(uid string) map[string]any {
	a.t.Helper()
	var r map[string]any
	a.get("/api/v1/provisioning/alert-rules/"+uid, &r)
	return r
}

func (a *grafanaAdmin) hasFolder(uid string) bool {
	return a.status("/api/folders/"+uid) == http.StatusOK
}

// setup adds the TestData datasource and the preview contact point, and
// returns an Editor service account token: the least the tool should need.
func (a *grafanaAdmin) setup() string {
	a.t.Helper()
	a.do(http.MethodPost, "/api/datasources", map[string]any{"name": "TestData", "uid": "testdata", "type": "grafana-testdata-datasource", "access": "proxy"}, nil)
	a.do(http.MethodPost, "/api/v1/provisioning/contact-points", map[string]any{"name": "preview-sink", "type": "webhook", "settings": map[string]any{"url": "http://127.0.0.1:9/preview-sink"}}, nil)
	// Token names are unique across the org, not per service account.
	name := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	var sa struct{ ID int }
	if s := a.do(http.MethodPost, "/api/serviceaccounts", map[string]any{"name": name, "role": "Editor"}, &sa); s/100 != 2 {
		a.t.Fatalf("creating service account: %d", s)
	}
	var tok struct{ Key string }
	if s := a.do(http.MethodPost, fmt.Sprintf("/api/serviceaccounts/%d/tokens", sa.ID), map[string]any{"name": name}, &tok); s/100 != 2 {
		a.t.Fatalf("creating token: %d", s)
	}
	return tok.Key
}

// fakeGitHub serves the few GitHub endpoints the tool calls.
type fakeGitHub struct {
	mu       sync.Mutex
	prs      map[int]map[string]any
	files    map[int][]string
	comments map[int][]map[string]any
	nextID   int64
}

func (f *fakeGitHub) setPR(n int, state string, merged bool, updated time.Time, files ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prs[n] = map[string]any{
		"number": n, "title": fmt.Sprintf("Change %d", n), "state": state, "merged": merged,
		"updated_at": updated.UTC().Format(time.RFC3339), "head": map[string]any{"sha": "0123456789abcdef"},
	}
	if files != nil {
		f.files[n] = files
	}
}

func (f *fakeGitHub) deletePR(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.prs, n)
}

func (f *fakeGitHub) comment(t *testing.T, n int) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.comments[n]) == 0 {
		t.Fatalf("PR %d has no comment", n)
	}
	return f.comments[n][len(f.comments[n])-1]["body"].(string)
}

func (f *fakeGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	num := func(r *http.Request, k string) int { n, _ := strconv.Atoi(r.PathValue(k)); return n }
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	body := func(r *http.Request) string {
		var b struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		return b.Body
	}
	lock := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { f.mu.Lock(); defer f.mu.Unlock(); h(w, r) }
	}
	mux.HandleFunc("GET /repos/{o}/{r}/pulls/{n}", lock(func(w http.ResponseWriter, r *http.Request) {
		pr, ok := f.prs[num(r, "n")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			reply(w, map[string]string{"message": "Not Found"})
			return
		}
		reply(w, pr)
	}))
	mux.HandleFunc("GET /repos/{o}/{r}/pulls/{n}/files", lock(func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]string{}
		if r.URL.Query().Get("page") == "1" {
			for _, name := range f.files[num(r, "n")] {
				out = append(out, map[string]string{"filename": name, "status": "modified"})
			}
		}
		reply(w, out)
	}))
	mux.HandleFunc("GET /repos/{o}/{r}/issues/{n}/comments", lock(func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			out = append(out, f.comments[num(r, "n")]...)
		}
		reply(w, out)
	}))
	mux.HandleFunc("POST /repos/{o}/{r}/issues/{n}/comments", lock(func(w http.ResponseWriter, r *http.Request) {
		f.nextID++
		n := num(r, "n")
		f.comments[n] = append(f.comments[n], map[string]any{"id": f.nextID, "body": body(r)})
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{"id": f.nextID})
	}))
	mux.HandleFunc("PATCH /repos/{o}/{r}/issues/comments/{id}", lock(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		b := body(r)
		for _, cs := range f.comments {
			for _, c := range cs {
				if c["id"] == id {
					c["body"] = b
					reply(w, c)
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	return mux
}
