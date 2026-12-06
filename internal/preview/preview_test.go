package preview

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var validUID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

func TestRepoKey(t *testing.T) {
	k := RepoKey("Acme/Observability")
	if len(k) != 8 || k != RepoKey("acme/observability") {
		t.Fatalf("RepoKey = %q, want 8 characters, same for any case", k)
	}
	if k == RepoKey("acme/other") {
		t.Fatal("two repositories got the same key")
	}
}

func TestFolderPR(t *testing.T) {
	if n, ok := FolderPR("abc123", FolderUID("abc123", 42)); !ok || n != 42 {
		t.Fatalf("round trip = %d, %v", n, ok)
	}
	for _, uid := range []string{"pr-other1-42", "pr-abc123-", "pr-abc123-x", "pr-abc123-07", "pr-abc123-0", "pr-abc123--4", "checkout"} {
		if _, ok := FolderPR("abc123", uid); ok {
			t.Errorf("FolderPR(%q) matched", uid)
		}
	}
}

func TestUID(t *testing.T) {
	if got := UID("abc123", 7, "checkout"); got != "abc123-7-checkout" {
		t.Errorf("short uid = %q", got)
	}
	a := UID("abc123", 7, "a-very-long-dashboard-uid-that-goes-on-and-on-1")
	b := UID("abc123", 7, "a-very-long-dashboard-uid-that-goes-on-and-on-2")
	if a == b || !validUID.MatchString(a) || !validUID.MatchString(b) {
		t.Errorf("long uids = %q, %q: want distinct and valid", a, b)
	}
	c := UID("abc123", 7, "has spaces/and.dots")
	d := UID("abc123", 7, "has-spaces-and-dots")
	if c == d || !validUID.MatchString(c) {
		t.Errorf("sanitized uid = %q, plain = %q: want distinct and valid", c, d)
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"10s": 10 * time.Second, "1m": time.Minute, "1h30m": 90 * time.Minute, "1d": 24 * time.Hour, "2w": 14 * 24 * time.Hour} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("parseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "m", "5", "5x", "0s", "1.5m"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("parseDuration(%q) succeeded", in)
		}
	}
}

func TestSeconds(t *testing.T) {
	for _, v := range []any{json.Number("60.5"), json.Number("-5"), 0, "soon", true} {
		if got, err := seconds(v); got != defaultInterval || err == nil {
			t.Errorf("seconds(%v) = %d, %v; want the default and an error", v, got, err)
		}
	}
	if got, err := seconds(json.Number("30")); got != 30 || err != nil {
		t.Errorf("seconds(30) = %d, %v", got, err)
	}
}

func TestLoad(t *testing.T) {
	r := Load([]string{
		"../../testdata/repo/dashboards/checkout.json",
		"../../testdata/repo/dashboards/payments-export.json",
		"../../testdata/repo/alerting/checkout-slo.yaml",
		"../../testdata/repo/package.json",
		"../../testdata/load/k8s-v1.json",
		"../../testdata/load/k8s-v2.json",
		"../../testdata/load/api-rules.json",
		"../../testdata/load/prometheus-rules.yaml",
		"../../testdata/load/two-docs.yaml",
		"../../testdata/load/broken.json",
		"../../testdata/load/missing.json",
	})

	var dash []string
	for _, d := range r.Dashboards {
		dash = append(dash, str(d.Model["uid"])+"="+str(d.Model["title"]))
	}
	if want := []string{"checkout=Checkout", "payments=Payments", "latency-overview=Latency overview"}; !reflect.DeepEqual(dash, want) {
		t.Errorf("dashboards = %v, want %v", dash, want)
	}

	var groups []string
	for _, g := range r.Groups {
		groups = append(groups, fmt.Sprintf("%s/%d/%d", g.Name, g.Interval, len(g.Rules)))
	}
	// api-rules.json has two groups named g, in different folders.
	if want := []string{"checkout-slo/10/1", "checkout-recording/60/1", "g/60/2", "g/60/1", "first/5400/1"}; !reflect.DeepEqual(groups, want) {
		t.Errorf("groups = %v, want %v", groups, want)
	}

	if len(r.Warnings) != 4 {
		t.Fatalf("warnings = %q, want v2, empty group, broken and missing", r.Warnings)
	}
	for i, want := range []string{"v2beta1 dashboards aren't supported", `group "empty" has no rules`, "broken.json: invalid JSON", "missing.json"} {
		if !strings.Contains(r.Warnings[i], want) {
			t.Errorf("warning %d = %q, want it to mention %q", i, r.Warnings[i], want)
		}
	}
}

func TestRule(t *testing.T) {
	orig := map[string]any{
		"id": 3, "orgID": 1, "provenance": "api", "updated": "x",
		"uid": "checkout-burn", "title": "Checkout burn",
		"labels":                map[string]any{"severity": "page"},
		"notification_settings": map[string]any{"receiver": "pagerduty", "group_by": []any{"x"}},
	}
	p := Preview{Repo: "acme/obs", PR: 7, ContactPoint: "previews"}
	r := p.Rule(orig, "g")

	if r["uid"] != UID(RepoKey("acme/obs"), 7, "checkout-burn") || r["title"] != "[PR #7] Checkout burn" {
		t.Errorf("uid, title = %v, %v", r["uid"], r["title"])
	}
	if r["folderUID"] != p.FolderUID() || r["ruleGroup"] != "g" {
		t.Errorf("folder, group = %v, %v", r["folderUID"], r["ruleGroup"])
	}
	for _, k := range []string{"id", "orgID", "provenance", "updated"} {
		if _, ok := r[k]; ok {
			t.Errorf("%s was kept", k)
		}
	}
	if want := map[string]any{"receiver": "previews"}; !reflect.DeepEqual(r["notification_settings"], want) {
		t.Errorf("notification_settings = %v, want %v", r["notification_settings"], want)
	}
	if want := map[string]any{"severity": "page", Label: "acme/obs#7"}; !reflect.DeepEqual(r["labels"], want) {
		t.Errorf("labels = %v, want %v", r["labels"], want)
	}
	if _, ok := r["isPaused"]; ok {
		t.Error("rule paused although there is a contact point")
	}
	// The input is left alone.
	if orig["title"] != "Checkout burn" || len(orig["labels"].(map[string]any)) != 1 || orig["notification_settings"].(map[string]any)["receiver"] != "pagerduty" {
		t.Errorf("input changed: %v", orig)
	}

	paused := Preview{Repo: "acme/obs", PR: 7}.Rule(orig, "g")
	if paused["isPaused"] != true || paused["notification_settings"] != nil {
		t.Errorf("without a contact point: isPaused = %v, notification_settings = %v", paused["isPaused"], paused["notification_settings"])
	}
	rec := p.Rule(map[string]any{"uid": "r", "record": map[string]any{"metric": "m"}}, "g")
	if rec["isPaused"] != true || rec["notification_settings"] != nil {
		t.Errorf("recording rule: isPaused = %v, notification_settings = %v", rec["isPaused"], rec["notification_settings"])
	}
	a := p.Rule(map[string]any{"title": "No uid"}, "g")
	b := p.Rule(map[string]any{"title": "No uid either"}, "g")
	if a["uid"] == b["uid"] || !validUID.MatchString(a["uid"].(string)) {
		t.Errorf("uids for rules without one = %v, %v", a["uid"], b["uid"])
	}
}

func TestDashboard(t *testing.T) {
	p := Preview{Repo: "acme/obs", PR: 7}
	d := p.Dashboard(Dashboard{Source: "a.json", Model: map[string]any{"id": 42, "uid": "pay", "title": "Payments", "version": 7}})
	if d["uid"] != UID(RepoKey("acme/obs"), 7, "pay") || d["title"] != "[PR #7] Payments" || d["id"] != nil {
		t.Errorf("dashboard = %v", d)
	}
	if _, ok := d["version"]; ok {
		t.Error("version was kept")
	}
	x := p.Dashboard(Dashboard{Source: "x.json", Model: map[string]any{"title": "X"}})
	y := p.Dashboard(Dashboard{Source: "y.json", Model: map[string]any{"title": "X"}})
	if x["uid"] == y["uid"] {
		t.Error("dashboards without a uid in different files got the same uid")
	}
}

func TestFolderTitle(t *testing.T) {
	p := Preview{Repo: "acme/obs", PR: 7}
	if got := p.FolderTitle("Fix it"); got != "acme/obs #7: Fix it" {
		t.Errorf("FolderTitle = %q", got)
	}
	if got := p.FolderTitle(strings.Repeat("é", 300)); len([]rune(got)) != 150 {
		t.Errorf("long title has %d runes, want 150", len([]rune(got)))
	}
}

func TestReport(t *testing.T) {
	r := Report{
		FolderTitle: "acme/obs #7: a | b", FolderURL: "https://g/dashboards/f/x", SHA: "0123456789abcdef",
		Dashboards: []Item{{Title: "[PR #7] D", URL: "https://g/d/1", Source: "d.json"}},
		Rules:      []Item{{Title: "[PR #7] R", Source: "r.yaml", Group: "g", Err: "boom"}},
		StaleDays:  7,
	}
	md := r.Markdown()
	for _, want := range []string{Marker, "acme/obs #7: a \\| b", "`0123456`", "[\\[PR #7\\] D](https://g/d/1)", "**failed**, boom", "paused", "after 7 days"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown is missing %q:\n%s", want, md)
		}
	}
	if !r.Failed() {
		t.Error("Failed() = false with a failed rule")
	}
	r.ContactPoint = "previews"
	r.Rules[0].Err = ""
	if r.Failed() || !strings.Contains(r.Markdown(), "only to the `previews` contact point") {
		t.Error("contact point report is wrong")
	}

	at := Report{FolderTitle: "t", Dashboards: []Item{{Title: "ping @oncall", URL: "u", Source: "a|b`c.json"}}, Warnings: []string{"x.json: `bad` @team\nline"}}
	if md := at.Markdown(); !strings.Contains(md, "[ping &#64;oncall](u)") || !strings.Contains(md, "`a\\|b'c.json`") || !strings.Contains(md, "- `x.json: 'bad' @team line`") {
		t.Errorf("escaping:\n%s", md)
	}
	if rm := Removed("gone.", []string{"a.json: invalid JSON"}); !strings.HasPrefix(rm, Marker) || !strings.Contains(rm, "Skipped:\n- `a.json: invalid JSON`") {
		t.Errorf("Removed = %q", rm)
	}
	long := Fit(strings.Repeat("é", maxComment))
	if len(long) > maxComment || !strings.HasSuffix(long, "The job log has everything.\n") || !utf8.ValidString(long) {
		t.Errorf("Fit: %d bytes, valid UTF-8 %v", len(long), utf8.ValidString(long))
	}

	many := Report{FolderTitle: "t"}
	for range maxRows + 3 {
		many.Dashboards = append(many.Dashboards, Item{Title: "d", URL: "u"})
	}
	if md := many.Markdown(); !strings.Contains(md, "and 3 more") || strings.Count(md, "](u)") != maxRows {
		t.Error("dashboard table isn't capped")
	}
}
