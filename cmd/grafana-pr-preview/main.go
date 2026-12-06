// Command grafana-pr-preview deploys the dashboards and alert rules a pull
// request changes into a Grafana folder of their own, and removes them when
// the pull request is merged, closed or left idle.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/unorig-username/grafana-pr-preview/internal/preview"
)

// version is set with -ldflags "-X main.version=..." or read from the module version.
var version = "dev"

const usage = `Usage:
  grafana-pr-preview deploy  --pr N [flags] [FILE...]
  grafana-pr-preview destroy --pr N [flags]
  grafana-pr-preview reap    [flags]
  grafana-pr-preview version

deploy   copies the dashboards and alert rules in FILE (default: the files
         the pull request changes) into a folder for the pull request,
         replacing what was there, and comments on the pull request.
destroy  deletes the pull request's folder.
reap     deletes the folders of pull requests that are closed, gone, or
         idle for --stale-days.

Environment:
  GRAFANA_URL, GRAFANA_TOKEN   Grafana and a service account token (Editor)
  GITHUB_TOKEN                 reads the pull request and comments on it;
                               without it, deploy needs FILE arguments
  GITHUB_REPOSITORY            owner/name, or --repo
  GITHUB_API_URL               for GitHub Enterprise Server

Exit status: 0 ok, 1 Grafana refused something, 2 bad usage or setup.

Flags:
`

// parentTitle names the folder that holds every preview.
const parentTitle = "PR previews"

type cli struct {
	stdout, stderr io.Writer
	getenv         func(string) string
	now            func() time.Time

	pr           int
	repo, title  string
	paths        string
	contactPoint string
	parent       string
	staleDays    int

	gf *preview.Grafana
	gh *preview.GitHub // nil without a token
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr, time.Now))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, now func() time.Time) int {
	c := &cli{stdout: stdout, stderr: stderr, getenv: getenv, now: now}
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	cmd := args[0]
	fs := flag.NewFlagSet("grafana-pr-preview "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, usage); fs.PrintDefaults() }
	fs.IntVar(&c.pr, "pr", 0, "pull request number")
	fs.StringVar(&c.repo, "repo", getenv("GITHUB_REPOSITORY"), "repository, owner/name")
	fs.StringVar(&c.title, "title", "", "pull request title, read from GitHub by default")
	fs.StringVar(&c.paths, "paths", "", "deploy: only changed files under these space-separated directories, files or globs")
	fs.StringVar(&c.contactPoint, "contact-point", "", "deploy: send preview alerts only here; empty pauses preview rules")
	fs.StringVar(&c.parent, "parent-folder", "pr-previews", "uid of the folder that holds every preview; empty for the top level")
	fs.IntVar(&c.staleDays, "stale-days", 7, "reap: remove previews of open pull requests idle this many days; 0 never")

	switch cmd {
	case "version", "--version", "-version":
		_, _ = fmt.Fprintln(stdout, "grafana-pr-preview", buildVersion())
		return 0
	case "help", "-h", "--help", "-help":
		fs.Usage()
		return 0
	case "deploy", "destroy", "reap":
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		fs.Usage()
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if err := c.setup(cmd, fs.NArg() > 0); err != nil {
		_, _ = fmt.Fprintln(stderr, "grafana-pr-preview:", err)
		return 2
	}

	var err error
	code := 0
	switch cmd {
	case "deploy":
		code, err = c.deploy(ctx, fs.Args())
	case "destroy":
		err = c.destroy(ctx)
	case "reap":
		err = c.reap(ctx)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "grafana-pr-preview:", err)
		return 2
	}
	return code
}

func (c *cli) setup(cmd string, haveFiles bool) error {
	url, token := c.getenv("GRAFANA_URL"), c.getenv("GRAFANA_TOKEN")
	if url == "" || token == "" {
		return errors.New("set GRAFANA_URL and GRAFANA_TOKEN")
	}
	if !strings.Contains(c.repo, "/") {
		return errors.New("set GITHUB_REPOSITORY or --repo to owner/name")
	}
	if cmd != "reap" && c.pr <= 0 {
		return errors.New("--pr is required")
	}
	c.gf = &preview.Grafana{URL: url, Token: token}
	if t := c.getenv("GITHUB_TOKEN"); t != "" {
		api := c.getenv("GITHUB_API_URL")
		if api == "" {
			api = "https://api.github.com"
		}
		c.gh = &preview.GitHub{API: api, Token: t, Repo: c.repo}
	}
	switch {
	case cmd == "deploy" && c.gh == nil && !haveFiles:
		return errors.New("deploy needs FILE arguments or GITHUB_TOKEN to list the pull request's files")
	case cmd == "reap" && c.gh == nil:
		return errors.New("reap needs GITHUB_TOKEN to check pull requests")
	}
	return nil
}

func (c *cli) deploy(ctx context.Context, files []string) (int, error) {
	p := preview.Preview{Repo: c.repo, PR: c.pr, ContactPoint: c.contactPoint}
	title, sha := c.title, ""
	if c.gh != nil {
		pr, err := c.gh.PR(ctx, c.pr)
		if err != nil {
			return 0, err
		}
		if title == "" {
			title = pr.Title
		}
		sha = pr.Head.SHA
		if len(files) == 0 {
			changed, err := c.gh.Files(ctx, c.pr)
			if err != nil {
				return 0, err
			}
			files = selectFiles(changed, c.paths)
		}
	}
	res := preview.Load(files)
	folder := p.FolderUID()

	// An external Alertmanager would route preview alerts by their labels,
	// straight to the real pager. Pause instead.
	if p.ContactPoint != "" && len(res.Groups) > 0 {
		ext, err := c.gf.ExternalAlertmanagers(ctx)
		switch {
		case err != nil:
			p.ContactPoint = ""
			res.Warnings = append(res.Warnings, fmt.Sprintf("couldn't check for external Alertmanagers (%v), so preview rules are paused", err))
		case ext:
			p.ContactPoint = ""
			res.Warnings = append(res.Warnings, "Grafana also sends alerts to an external Alertmanager, which ignores contact points, so preview rules are paused")
		}
	}

	exists, err := c.folderExists(ctx, folder)
	if err != nil {
		return 0, err
	}
	if res.Empty() {
		for _, w := range res.Warnings {
			_, _ = fmt.Fprintln(c.stdout, "skipped", w)
		}
		_, _ = fmt.Fprintln(c.stdout, "No dashboards or alert rules to preview.")
		if exists {
			return 0, c.remove(ctx, folder, "this PR no longer changes any dashboards or alert rules.")
		}
		return 0, nil
	}

	// Start from an empty folder each time, so files removed from the pull
	// request disappear from the preview too.
	if c.parent != "" {
		if err := c.gf.EnsureFolder(ctx, c.parent, parentTitle, ""); err != nil {
			return 0, err
		}
	}
	if exists {
		if err := c.gf.DeleteFolder(ctx, folder); err != nil {
			return 0, err
		}
	}
	if err := c.gf.CreateFolder(ctx, folder, p.FolderTitle(title), c.parent); err != nil {
		return 0, err
	}

	report := preview.Report{
		FolderTitle:  p.FolderTitle(title),
		FolderURL:    c.gf.Link("/dashboards/f/" + folder),
		SHA:          sha,
		Warnings:     res.Warnings,
		ContactPoint: p.ContactPoint,
		StaleDays:    c.staleDays,
	}
	message := fmt.Sprintf("Preview of %s #%d", c.repo, c.pr)
	seen := map[string]string{}
	for _, d := range res.Dashboards {
		m := p.Dashboard(d)
		uid, _ := m["uid"].(string)
		it := preview.Item{Title: fmt.Sprint(m["title"]), URL: c.gf.Link("/d/" + uid), Source: d.Source}
		if prev, dup := seen[uid]; dup {
			it.Err = "same uid as the dashboard in " + prev
		} else if err := c.gf.PutDashboard(ctx, m, folder, message); err != nil {
			it.Err = err.Error()
		}
		seen[uid] = d.Source
		report.Dashboards = append(report.Dashboards, it)
	}

	// Groups from different folders can share a name; in one preview folder
	// they would replace each other.
	names := map[string]int{}
	for _, g := range res.Groups {
		name := g.Name
		if name == "" {
			name = "default"
		}
		if names[name]++; names[name] > 1 {
			name = fmt.Sprintf("%s (%d)", name, names[name])
		}
		rules := make([]map[string]any, len(g.Rules))
		for i, r := range g.Rules {
			rules[i] = p.Rule(r, name)
		}
		err := c.gf.PutRuleGroup(ctx, folder, name, g.Interval, rules)
		for _, r := range rules {
			uid, _ := r["uid"].(string)
			it := preview.Item{Title: fmt.Sprint(r["title"]), URL: c.gf.Link("/alerting/grafana/" + uid + "/view"), Source: g.Source, Group: name}
			if err != nil {
				it.Err = err.Error()
			}
			report.Rules = append(report.Rules, it)
		}
	}

	_, _ = fmt.Fprint(c.stdout, report.Text())
	md := report.Markdown()
	c.summary(md)
	if c.gh != nil {
		if err := c.gh.Comment(ctx, c.pr, md, true); err != nil {
			return 0, fmt.Errorf("commenting on the pull request (does the job have pull-requests: write?): %w", err)
		}
	}
	if report.Failed() {
		return 1, nil
	}
	return 0, nil
}

func (c *cli) destroy(ctx context.Context) error {
	reason := "removed by hand."
	if c.gh != nil {
		pr, err := c.gh.PR(ctx, c.pr)
		if err != nil {
			return err
		}
		reason = closedReason(pr, reason)
	}
	folder := preview.Preview{Repo: c.repo, PR: c.pr}.FolderUID()
	exists, err := c.folderExists(ctx, folder)
	if err != nil {
		return err
	}
	if !exists {
		_, _ = fmt.Fprintln(c.stdout, "No preview to remove.")
		return nil
	}
	return c.remove(ctx, folder, reason)
}

func (c *cli) reap(ctx context.Context) error {
	folders, err := c.previewFolders(ctx)
	if err != nil {
		return err
	}
	key := preview.RepoKey(c.repo)
	stale := time.Duration(c.staleDays) * 24 * time.Hour
	var errs []error
	removed := 0
	for _, f := range folders {
		n, ok := preview.FolderPR(key, f.UID)
		if !ok {
			continue
		}
		pr, err := c.gh.PR(ctx, n)
		var reason string
		switch {
		case preview.IsStatus(err, http.StatusNotFound):
			reason = "" // the pull request is gone, so there is nothing to comment on
		case err != nil:
			errs = append(errs, err)
			continue
		case pr.State == "closed":
			reason = closedReason(pr, "this PR was closed.")
		case c.staleDays > 0 && c.now().Sub(pr.UpdatedAt) > stale:
			reason = fmt.Sprintf("no activity for %d days. Push a commit to bring it back.", c.staleDays)
		default:
			continue
		}
		c.pr = n
		if err := c.remove(ctx, f.UID, reason); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	_, _ = fmt.Fprintf(c.stdout, "Removed %d of %d previews.\n", removed, countOwn(folders, key))
	return errors.Join(errs...)
}

// remove deletes a preview folder and, given a reason, says so on its pull request.
func (c *cli) remove(ctx context.Context, folder, reason string) error {
	if err := c.gf.DeleteFolder(ctx, folder); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.stdout, "Removed %s (#%d): %s\n", folder, c.pr, reason)
	if c.gh == nil || reason == "" {
		return nil
	}
	return c.gh.Comment(ctx, c.pr, preview.Removed(reason), false)
}

// previewFolders lists the folders previews live in. A parent that doesn't
// exist yet holds no previews.
func (c *cli) previewFolders(ctx context.Context) ([]preview.Folder, error) {
	fs, err := c.gf.Folders(ctx, c.parent)
	if c.parent != "" && preview.IsStatus(err, http.StatusNotFound) {
		return nil, nil
	}
	return fs, err
}

// folderExists checks by listing, since Grafana answers 403, not 404, to a
// service account asking for a folder that doesn't exist.
func (c *cli) folderExists(ctx context.Context, uid string) (bool, error) {
	fs, err := c.previewFolders(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(fs, func(f preview.Folder) bool { return f.UID == uid }), nil
}

func (c *cli) summary(md string) {
	p := c.getenv("GITHUB_STEP_SUMMARY")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		_, _ = fmt.Fprintln(c.stderr, "job summary:", err)
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintln(f, md)
}

func closedReason(pr preview.PullRequest, open string) string {
	switch {
	case pr.Merged:
		return "this PR was merged."
	case pr.State == "closed":
		return "this PR was closed."
	}
	return open
}

func countOwn(fs []preview.Folder, key string) int {
	n := 0
	for _, f := range fs {
		if _, ok := preview.FolderPR(key, f.UID); ok {
			n++
		}
	}
	return n
}

// selectFiles keeps the JSON and YAML files under paths: directories,
// exact files or path.Match globs. No paths keeps them all.
func selectFiles(files []string, paths string) []string {
	pats := strings.Fields(paths)
	var out []string
	for _, f := range files {
		switch strings.ToLower(filepath.Ext(f)) {
		case ".json", ".yaml", ".yml":
		default:
			continue
		}
		if len(pats) == 0 || slices.ContainsFunc(pats, func(p string) bool { return matches(p, f) }) {
			out = append(out, f)
		}
	}
	return out
}

func matches(pattern, file string) bool {
	pattern = strings.TrimPrefix(pattern, "./")
	if file == pattern || strings.HasPrefix(file, strings.TrimSuffix(pattern, "/")+"/") {
		return true
	}
	ok, _ := path.Match(pattern, file)
	return ok
}

func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}
