package preview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestFilesPaginatesAndSkipsRemoved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := map[int]int{1: 100, 2: 3}[page]
		var fs []map[string]string
		for i := range n {
			status := "modified"
			if page == 2 && i == 0 {
				status = "removed"
			}
			fs = append(fs, map[string]string{"filename": fmt.Sprintf("p%d/%d.json", page, i), "status": status})
		}
		_ = json.NewEncoder(w).Encode(fs)
	}))
	defer srv.Close()

	gh := &GitHub{API: srv.URL, Token: "tok", Repo: "acme/obs"}
	files, err := gh.Files(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 102 || files[100] != "p2/1.json" {
		t.Errorf("got %d files, [100] = %q", len(files), files[100])
	}
}

func TestComment(t *testing.T) {
	var calls []string
	existing := []map[string]any{{"id": 1, "body": "unrelated"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(existing)
		}
	}))
	defer srv.Close()
	gh := &GitHub{API: srv.URL, Token: "tok", Repo: "acme/obs"}
	ctx := context.Background()

	if err := gh.Comment(ctx, 7, Removed("gone", nil), false); err != nil {
		t.Fatal(err)
	}
	if err := gh.Comment(ctx, 7, "hi", true); err != nil {
		t.Fatal(err)
	}
	// Someone quoting the marker isn't our comment; ours start with it.
	existing = append(existing, map[string]any{"id": 50, "body": "see " + Marker}, map[string]any{"id": 99, "body": Marker + "\nours"})
	if err := gh.Comment(ctx, 7, "again", true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /repos/acme/obs/issues/7/comments",
		"GET /repos/acme/obs/issues/7/comments", "POST /repos/acme/obs/issues/7/comments",
		"GET /repos/acme/obs/issues/7/comments", "PATCH /repos/acme/obs/issues/comments/99",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %q\nwant    %q", calls, want)
	}
}

func TestExternalAlertmanagers(t *testing.T) {
	for body, want := range map[string]bool{
		`{"alertmanagersChoice":"internal","numExternalAlertmanagers":2}`: false,
		`{"alertmanagersChoice":"all","numExternalAlertmanagers":0}`:      false,
		`{"alertmanagersChoice":"all","numExternalAlertmanagers":1}`:      true,
		`{"alertmanagersChoice":"external","numExternalAlertmanagers":0}`: true,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		got, err := (&Grafana{URL: srv.URL}).ExternalAlertmanagers(context.Background())
		srv.Close()
		if err != nil || got != want {
			t.Errorf("%s: got %v, %v; want %v", body, got, err, want)
		}
	}
}

func TestGrafanaRequests(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery+" provenance="+r.Header.Get("X-Disable-Provenance"))
		switch {
		case r.URL.Path == "/api/folders" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"a folder with the same UID already exists"}`))
		case r.URL.Path == "/api/folders":
			_, _ = w.Write([]byte(`[{"uid":"a","title":"A"}]`))
		case strings.HasPrefix(r.URL.Path, "/api/dashboards"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"Dashboard spec is missing required title property"}`))
		}
	}))
	defer srv.Close()
	g := &Grafana{URL: srv.URL + "/", Token: "tok"}
	ctx := context.Background()

	if err := g.EnsureFolder(ctx, "pr-previews", "PR previews", ""); err != nil {
		t.Errorf("EnsureFolder on an existing folder: %v", err)
	}
	if fs, err := g.Folders(ctx, "pr-previews"); err != nil || len(fs) != 1 {
		t.Errorf("Folders = %v, %v", fs, err)
	}
	if err := g.PutRuleGroup(ctx, "f", "a/b c", 60, nil); err != nil {
		t.Error(err)
	}
	if err := g.DeleteFolder(ctx, "f"); err != nil {
		t.Error(err)
	}
	err := g.PutDashboard(ctx, map[string]any{}, "f", "m")
	if !IsStatus(err, http.StatusBadRequest) || err.Error() != "POST /api/dashboards/db: 400 Dashboard spec is missing required title property" {
		t.Errorf("PutDashboard error = %v", err)
	}
	want := []string{
		"POST /api/folders? provenance=",
		"GET /api/folders?limit=1000&page=1&parentUid=pr-previews provenance=",
		"PUT /api/v1/provisioning/folder/f/rule-groups/a%2Fb%20c? provenance=true",
		"DELETE /api/folders/f?forceDeleteRules=true provenance=",
		"POST /api/dashboards/db? provenance=",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests =\n%q\nwant\n%q", got, want)
	}
	if g.Link("/d/x") != srv.URL+"/d/x" {
		t.Errorf("Link = %q", g.Link("/d/x"))
	}
}
