# grafana-pr-preview

Preview a pull request's Grafana dashboards and alert rules in a real
Grafana before you merge. Each pull request gets its own folder with
copies of the dashboards and alert rules it changes, plus a comment
with links. The folder is deleted when the pull request is merged or
closed, or after it sits idle for a week.

```
PR previews/
  acme/observability #42: Tighten checkout SLO
    [PR #42] Checkout                     dashboard
    [PR #42] Checkout error budget burn   alert rule
```

The previews run against your real datasources, so reviewers see the
change on real data instead of reading JSON diffs.

## Why

Dashboards and alert rules in Git get reviewed as JSON or YAML diffs. A
moved panel, a broken variable or an alert that would never fire is
hard to spot that way. Grafana's own Git Sync can preview dashboards
in pull requests, but only when Grafana manages the repository, and it
doesn't cover alert rules. This tool works with any repository layout,
alert rules included. CI tests it against Grafana 13.3; it uses APIs
that Grafana has had since version 11.

## Set up

1. In Grafana, create a service account with the **Editor** role and
   a token for it. Save the token as a repository secret, for example
   `GRAFANA_PREVIEW_TOKEN`.
2. Optional: create a contact point for preview alerts, such as a
   `#alert-previews` Slack channel. Without one, preview alert rules are
   paused (see [Alert safety](#alert-safety)). Create it a few minutes
   before your first preview, since Grafana takes a moment to apply new
   contact points.
3. Add this workflow:

```yaml
name: grafana preview

on:
  pull_request:
    types: [opened, reopened, synchronize, closed]
  schedule:
    - cron: "0 6 * * *" # removes previews of idle pull requests
  workflow_dispatch:

permissions:
  contents: read
  pull-requests: write

# One run at a time per pull request, so a deploy and a destroy never overlap.
concurrency:
  group: grafana-preview-${{ github.event.pull_request.number || 'reap' }}

jobs:
  preview:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7.0.1
        if: github.event_name == 'pull_request' && github.event.action != 'closed'
      - uses: unorig-username/grafana-pr-preview@v0.1.0
        with:
          grafana-url: https://grafana.example.com
          grafana-token: ${{ secrets.GRAFANA_PREVIEW_TOKEN }}
          contact-point: alert-previews # optional
          paths: dashboards/ alerting/ # optional
```

The action picks what to do from the event: it deploys on pull request
pushes, destroys when a pull request closes, and reaps idle previews on
the schedule.

## What it does

**deploy**, on every push to a pull request:

- Reads the files the pull request changes (only those under `paths`, if
  set) and keeps the ones that hold dashboards or alert rules.
- Replaces the pull request's preview folder with fresh copies, so files
  dropped from the pull request disappear from the preview too.
- Comments on the pull request with links to every dashboard and rule,
  and updates that same comment on later pushes. Anything Grafana
  rejects, such as a dashboard with no title, is listed in the comment
  with Grafana's error, and the job fails.

**destroy**, when the pull request is merged or closed: deletes the
folder and everything in it, and edits the comment to say so.

**reap**, on a schedule: deletes previews whose pull request is closed
or has had no activity (no pushes, comments or reviews) for
`stale-days`. A push to an idle pull request brings its preview back.
If GitHub can't find a pull request, reap keeps its preview and fails,
since that almost always means the token can't read the repository.

## Naming

| | Original | Preview |
| --- | --- | --- |
| Folder | | `PR previews / acme/observability #42: Tighten checkout SLO` |
| Folder uid | | `pr-<repo key>-42` |
| Dashboard or rule uid | `checkout` | `<repo key>-42-checkout` |
| Title | `Checkout` | `[PR #42] Checkout` |
| Rule label | | `grafana_pr_preview="acme/observability#42"` |

The repo key is a short hash of the repository name, so several
repositories can share one Grafana. The folder title names the
repository too, and nothing is replaced or deleted unless both match, so
even a key collision can't touch another repository's preview. Uids
longer than Grafana's 40 characters are cut and given a hash suffix, so
they stay unique.

## Alert safety

A preview copy of a paging alert must never page anyone. So the
preview copy of a rule never uses your notification policies:

- With `contact-point` set, every preview rule sends straight to that
  contact point, whatever its labels say. This was checked against
  Grafana 13.3.1 with a webhook listener: a preview rule labeled
  `severity=page`, under a policy tree that sends `severity=page` to a
  pager, reached only the preview contact point.
- Without `contact-point`, preview rules are paused. You can still open
  them, see their queries and run them in the editor; they just never
  notify. Don't unpause one by hand: with no contact point, it would go
  through your real notification policies.
- Recording rules are always paused, since they would write series into
  a real datasource.
- If Grafana also sends alerts to an external Alertmanager, which routes
  by labels and ignores contact points, preview rules are paused, and
  the comment says why. If the tool can't read that setting, it pauses
  too.

## Inputs

| Input | Default | |
| --- | --- | --- |
| `grafana-url` | | Grafana URL. |
| `grafana-token` | | Service account token with the Editor role. Empty skips the preview, which is what happens on pull requests from forks and Dependabot, since they can't read secrets. |
| `contact-point` | | Contact point for preview alerts. Empty pauses preview rules. |
| `paths` | every changed file | Space-separated directories, files or globs to preview from. Globs follow Go's `path.Match`, so `*` stays within one directory and there is no `**`; name a directory to include everything under it. |
| `stale-days` | `7` | Days without activity before a preview is reaped. `0` keeps it until the pull request closes. |
| `parent-folder` | `pr-previews` | uid of the folder that holds every preview. Empty puts them at the top level. |
| `command` | from the event | `deploy`, `destroy` or `reap`. |
| `pr` | the event's | Pull request number. |
| `github-token` | `github.token` | Reads the pull request and comments on it. |
| `version` | the pinned tag | Release to download. Set it if you pin the action to a commit SHA. |

## Supported files

- Dashboards: Grafana dashboard JSON, the export format with a
  `dashboard` key, and `dashboard.grafana.app` v0 and v1 resources (the
  format Git Sync writes). v2 dashboards are skipped with a note.
- Alert rules: file provisioning YAML or JSON (`apiVersion: 1` with
  `groups`, also what Grafana's export produces) and provisioning API
  JSON (one rule or an array).

Other JSON and YAML files, such as `package.json` or Prometheus rule
files, are ignored. Terraform isn't supported: its references, such as
datasource uids from variables, can't be resolved outside Terraform.

## On your own machine

```sh
go install github.com/unorig-username/grafana-pr-preview/cmd/grafana-pr-preview@latest

export GRAFANA_URL=https://grafana.example.com GRAFANA_TOKEN=...
grafana-pr-preview deploy --repo acme/observability --pr 42 --title "Try it" dashboards/checkout.json
grafana-pr-preview destroy --repo acme/observability --pr 42
```

Without `GITHUB_TOKEN`, deploy takes files as arguments and doesn't
comment. Binaries for Linux, macOS and Windows are on the
[Releases](https://github.com/unorig-username/grafana-pr-preview/releases)
page.

## Limits

- Panel links and library panels still point at the original
  dashboards, not their previews.
- Each push recreates the folder, so alert state and history in a
  preview start over.
- Contact points and notification policies aren't previewed.

## Development

```sh
docker run -d -p 3300:3000 -e GF_SECURITY_ADMIN_PASSWORD=admin grafana/grafana:13.3.1
GRAFANA_TEST_URL=http://localhost:3300 go test -race ./...
```

Without `GRAFANA_TEST_URL`, the end-to-end test is skipped. CI runs it
against Grafana 13.3.1.

## License

MIT
