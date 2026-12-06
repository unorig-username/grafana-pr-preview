package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// APIError is a non-2xx response from Grafana or GitHub.
type APIError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// IsStatus reports whether err is an APIError with this status.
func IsStatus(err error, status int) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == status
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

func call(ctx context.Context, method, base, path string, header http.Header, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header = header.Clone()
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		if len(e.Message) > 300 {
			e.Message = e.Message[:300] + "…"
		}
		p, _, _ := strings.Cut(path, "?")
		return &APIError{Method: method, Path: p, Status: resp.StatusCode, Message: e.Message}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Grafana is the Grafana HTTP API, called with a service account token.
type Grafana struct {
	URL   string
	Token string
}

// Folder is a Grafana folder.
type Folder struct {
	UID   string `json:"uid"`
	Title string `json:"title"`
}

func (g *Grafana) call(ctx context.Context, method, path string, body, out any, extra ...string) error {
	h := http.Header{"Authorization": {"Bearer " + g.Token}, "Accept": {"application/json"}}
	for i := 0; i+1 < len(extra); i += 2 {
		h.Set(extra[i], extra[i+1])
	}
	return call(ctx, method, g.URL, path, h, body, out)
}

// Link is the full URL of a path in Grafana.
func (g *Grafana) Link(path string) string { return strings.TrimRight(g.URL, "/") + path }

// Folders lists the folders directly inside parent, or the top level for "".
func (g *Grafana) Folders(ctx context.Context, parent string) ([]Folder, error) {
	const limit = 1000
	var all []Folder
	for page := 1; ; page++ {
		q := url.Values{"limit": {strconv.Itoa(limit)}, "page": {strconv.Itoa(page)}}
		if parent != "" {
			q.Set("parentUid", parent)
		}
		var fs []Folder
		if err := g.call(ctx, http.MethodGet, "/api/folders?"+q.Encode(), nil, &fs); err != nil {
			return nil, err
		}
		all = append(all, fs...)
		if len(fs) < limit {
			return all, nil
		}
	}
}

// CreateFolder creates a folder inside parent, or at the top level for "".
func (g *Grafana) CreateFolder(ctx context.Context, uid, title, parent string) error {
	body := map[string]any{"uid": uid, "title": title}
	if parent != "" {
		body["parentUid"] = parent
	}
	return g.call(ctx, http.MethodPost, "/api/folders", body, nil)
}

// EnsureFolder creates a folder unless one with this uid already exists.
func (g *Grafana) EnsureFolder(ctx context.Context, uid, title, parent string) error {
	if err := g.CreateFolder(ctx, uid, title, parent); err != nil && !IsStatus(err, http.StatusConflict) {
		return err
	}
	return nil
}

// DeleteFolder deletes a folder with everything in it, alert rules included.
func (g *Grafana) DeleteFolder(ctx context.Context, uid string) error {
	return g.call(ctx, http.MethodDelete, "/api/folders/"+url.PathEscape(uid)+"?forceDeleteRules=true", nil, nil)
}

// PutDashboard creates or replaces a dashboard in a folder.
func (g *Grafana) PutDashboard(ctx context.Context, model map[string]any, folder, message string) error {
	body := map[string]any{"dashboard": model, "folderUid": folder, "overwrite": true, "message": message}
	return g.call(ctx, http.MethodPost, "/api/dashboards/db", body, nil)
}

// ExternalAlertmanagers reports whether Grafana also sends alerts to an
// external Alertmanager, which routes by labels and ignores a rule's contact
// point.
func (g *Grafana) ExternalAlertmanagers(ctx context.Context) (bool, error) {
	var cfg struct {
		Choice string `json:"alertmanagersChoice"`
		N      int    `json:"numExternalAlertmanagers"`
	}
	if err := g.call(ctx, http.MethodGet, "/api/v1/ngalert", nil, &cfg); err != nil {
		return false, err
	}
	return cfg.Choice == "external" || (cfg.Choice == "all" && cfg.N > 0), nil
}

// PutRuleGroup creates or replaces an alert rule group in a folder. The rules
// are left editable in the Grafana UI, so reviewers can try changes on them.
func (g *Grafana) PutRuleGroup(ctx context.Context, folder, name string, interval int64, rules []map[string]any) error {
	path := "/api/v1/provisioning/folder/" + url.PathEscape(folder) + "/rule-groups/" + url.PathEscape(name)
	body := map[string]any{"title": name, "interval": interval, "rules": rules}
	return g.call(ctx, http.MethodPut, path, body, nil, "X-Disable-Provenance", "true")
}

// GitHub is the GitHub REST API for one repository.
type GitHub struct {
	API   string // https://api.github.com, or GITHUB_API_URL on GitHub Enterprise Server
	Token string
	Repo  string // owner/name
}

// PullRequest is the part of a pull request this tool reads.
type PullRequest struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func (gh *GitHub) call(ctx context.Context, method, path string, body, out any) error {
	h := http.Header{
		"Authorization":        {"Bearer " + gh.Token},
		"Accept":               {"application/vnd.github+json"},
		"X-Github-Api-Version": {"2022-11-28"},
	}
	return call(ctx, method, gh.API, path, h, body, out)
}

// PR reads a pull request.
func (gh *GitHub) PR(ctx context.Context, n int) (PullRequest, error) {
	var pr PullRequest
	err := gh.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", gh.Repo, n), nil, &pr)
	return pr, err
}

// Files lists the files a pull request adds or changes, leaving out removed
// ones. GitHub lists at most 3000.
func (gh *GitHub) Files(ctx context.Context, n int) ([]string, error) {
	var out []string
	for page := 1; ; page++ {
		var fs []struct {
			Filename string `json:"filename"`
			Status   string `json:"status"`
		}
		path := fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100&page=%d", gh.Repo, n, page)
		if err := gh.call(ctx, http.MethodGet, path, nil, &fs); err != nil {
			return nil, err
		}
		for _, f := range fs {
			if f.Status != "removed" {
				out = append(out, f.Filename)
			}
		}
		if len(fs) < 100 {
			return out, nil
		}
	}
}

// Comment replaces the body of this tool's comment on a pull request. With
// no comment yet, it creates one only when create is true, so a PR that never
// had a preview doesn't get a comment about removing one.
func (gh *GitHub) Comment(ctx context.Context, n int, body string, create bool) error {
	id, err := gh.findComment(ctx, n)
	if err != nil {
		return err
	}
	switch {
	case id != 0:
		return gh.call(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/comments/%d", gh.Repo, id), map[string]string{"body": body}, nil)
	case create:
		return gh.call(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", gh.Repo, n), map[string]string{"body": body}, nil)
	}
	return nil
}

func (gh *GitHub) findComment(ctx context.Context, n int) (int64, error) {
	for page := 1; ; page++ {
		var cs []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100&page=%d", gh.Repo, n, page)
		if err := gh.call(ctx, http.MethodGet, path, nil, &cs); err != nil {
			return 0, err
		}
		for _, c := range cs {
			if strings.Contains(c.Body, Marker) {
				return c.ID, nil
			}
		}
		if len(cs) < 100 {
			return 0, nil
		}
	}
}
