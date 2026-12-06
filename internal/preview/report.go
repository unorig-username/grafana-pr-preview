package preview

import (
	"fmt"
	"strings"
)

// Marker finds this tool's comment among a pull request's comments.
const Marker = "<!-- grafana-pr-preview -->"

// maxRows caps each table in the comment.
const maxRows = 50

// Item is one deployed dashboard or alert rule.
type Item struct {
	Title, URL, Source, Group string
	Err                       string // why Grafana refused it
}

// Report describes a deployed preview.
type Report struct {
	FolderTitle, FolderURL string
	SHA                    string
	Dashboards, Rules      []Item
	Warnings               []string
	ContactPoint           string
	StaleDays              int
}

func (r Report) items() []Item {
	return append(append([]Item(nil), r.Dashboards...), r.Rules...)
}

// Failed reports whether Grafana refused anything.
func (r Report) Failed() bool {
	for _, it := range r.items() {
		if it.Err != "" {
			return true
		}
	}
	return false
}

// Markdown renders the report for a pull request comment or job summary.
func (r Report) Markdown() string {
	var b strings.Builder
	b.WriteString(Marker + "\n### Grafana preview\n\n")
	fmt.Fprintf(&b, "[%s](%s)", cell(r.FolderTitle), r.FolderURL)
	if r.SHA != "" {
		fmt.Fprintf(&b, " at `%.7s`", r.SHA)
	}
	b.WriteString("\n")

	if len(r.Dashboards) > 0 {
		b.WriteString("\n| Dashboard | File |\n| --- | --- |\n")
		for i, it := range r.Dashboards {
			if i == maxRows {
				fmt.Fprintf(&b, "| and %d more | |\n", len(r.Dashboards)-maxRows)
				break
			}
			fmt.Fprintf(&b, "| %s | %s |\n", link(it), code(it.Source))
		}
	}
	if len(r.Rules) > 0 {
		b.WriteString("\n| Alert rule | Group | File |\n| --- | --- | --- |\n")
		for i, it := range r.Rules {
			if i == maxRows {
				fmt.Fprintf(&b, "| and %d more | | |\n", len(r.Rules)-maxRows)
				break
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", link(it), cell(it.Group), code(it.Source))
		}
		if r.ContactPoint != "" {
			fmt.Fprintf(&b, "\nPreview alerts go only to the `%s` contact point, never through your notification policies. Recording rules are paused.\n", r.ContactPoint)
		} else {
			b.WriteString("\nPreview alert rules are paused, so nothing notifies. Don't unpause them: without a contact point, they would go through your real notification policies. Set `contact-point` to watch them fire.\n")
		}
	}
	skipped(&b, r.Warnings)
	b.WriteString("\nRemoved when this PR is merged or closed")
	if r.StaleDays > 0 {
		fmt.Fprintf(&b, ", or after %d days without activity", r.StaleDays)
	}
	b.WriteString(".\n")
	return b.String()
}

// Text renders the report for the job log.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n  %s\n", r.FolderTitle, r.FolderURL)
	for _, it := range r.items() {
		if it.Err != "" {
			fmt.Fprintf(&b, "FAILED %s (%s): %s\n", it.Title, it.Source, it.Err)
		} else {
			fmt.Fprintf(&b, "ok     %s\n  %s\n", it.Title, it.URL)
		}
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "skipped %s\n", w)
	}
	return b.String()
}

// Removed is the comment left once a preview is gone, with the files that
// couldn't be read, if that is why.
func Removed(reason string, warnings []string) string {
	var b strings.Builder
	b.WriteString(Marker + "\n### Grafana preview\n\nRemoved: " + reason + "\n")
	skipped(&b, warnings)
	return b.String()
}

// maxComment stays under GitHub's limit of 65,536 characters per comment.
const maxComment = 65000

// Fit cuts a comment that GitHub would refuse as too long.
func Fit(md string) string {
	if len(md) <= maxComment {
		return md
	}
	return strings.ToValidUTF8(md[:maxComment-200], "") + "\n\nCut to fit GitHub's comment limit. The job log has everything.\n"
}

// skipped lists files that couldn't be read. Each sits in a code span, so
// nothing in a file name or parser error renders as Markdown or a mention.
func skipped(b *strings.Builder, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	b.WriteString("\nSkipped:\n")
	for i, w := range warnings {
		if i == maxRows {
			fmt.Fprintf(b, "- and %d more\n", len(warnings)-maxRows)
			break
		}
		fmt.Fprintf(b, "- `%s`\n", strings.NewReplacer("`", "'", "\n", " ").Replace(w))
	}
}

func link(it Item) string {
	if it.Err != "" {
		return fmt.Sprintf("%s: **failed**, %s", cell(it.Title), cell(it.Err))
	}
	return fmt.Sprintf("[%s](%s)", cell(it.Title), it.URL)
}

// code puts a file name in a table cell as a code span.
func code(s string) string {
	return "`" + strings.NewReplacer("|", `\|`, "`", "'", "\n", " ").Replace(s) + "`"
}

// cell keeps text from breaking a Markdown table or link, or mentioning someone.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ", "[", `\[`, "]", `\]`, "@", "&#64;").Replace(s)
}
