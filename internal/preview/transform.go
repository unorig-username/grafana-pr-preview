package preview

import "fmt"

// Label is added to every preview rule, so its alerts are easy to find or silence.
const Label = "grafana_pr_preview"

// Preview is one pull request's preview.
type Preview struct {
	Repo string
	PR   int
	// ContactPoint receives every preview alert. Empty pauses the rules,
	// so they can be inspected but never notify.
	ContactPoint string
}

// FolderUID is the folder that holds everything in this preview.
func (p Preview) FolderUID() string { return FolderUID(RepoKey(p.Repo), p.PR) }

// FolderTitle names the preview folder after the pull request.
func (p Preview) FolderTitle(prTitle string) string {
	t := fmt.Sprintf("%s #%d", p.Repo, p.PR)
	if prTitle != "" {
		t += ": " + prTitle
	}
	if r := []rune(t); len(r) > 150 {
		t = string(r[:149]) + "…"
	}
	return t
}

func (p Preview) uid(orig string) string { return UID(RepoKey(p.Repo), p.PR, orig) }

func (p Preview) title(t string) string {
	if t == "" {
		return t
	}
	return fmt.Sprintf("[PR #%d] %s", p.PR, t)
}

// Dashboard returns a copy of the dashboard renamed for the preview.
func (p Preview) Dashboard(d Dashboard) map[string]any {
	m := clone(d.Model)
	orig := str(m["uid"])
	if orig == "" {
		orig = "d" + shortHash(d.Source)[:10]
	}
	m["uid"] = p.uid(orig)
	m["title"] = p.title(str(m["title"]))
	m["id"] = nil
	delete(m, "version")
	return m
}

// Rule returns a copy of an alert rule renamed for the preview and moved into
// its folder and group. Its notification routing is replaced so it can never
// reach the real notification policies: it goes straight to the preview
// contact point, or is paused when there is none. Recording rules are always
// paused, since they would write into a real datasource.
func (p Preview) Rule(r map[string]any, group string) map[string]any {
	m := clone(r)
	for _, k := range []string{"id", "updated", "provenance", "orgID", "orgId"} {
		delete(m, k)
	}
	orig := str(m["uid"])
	if orig == "" {
		orig = "r" + shortHash(group + "\x00" + str(m["title"]))[:10]
	}
	m["uid"] = p.uid(orig)
	m["title"] = p.title(str(m["title"]))
	m["folderUID"] = p.FolderUID()
	m["ruleGroup"] = group

	labels := map[string]any{}
	if l, ok := m["labels"].(map[string]any); ok {
		labels = clone(l)
	}
	labels[Label] = fmt.Sprintf("%s#%d", p.Repo, p.PR)
	m["labels"] = labels

	if p.ContactPoint == "" || m["record"] != nil {
		m["isPaused"] = true
		delete(m, "notification_settings")
	} else {
		m["notification_settings"] = map[string]any{"receiver": p.ContactPoint}
	}
	return m
}
