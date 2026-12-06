# Changelog

## 0.1.0 (2026-11-16)

First release.

- `deploy` copies the dashboards and alert rules a pull request changes
  into a Grafana folder for that pull request, renamed so nothing
  collides, and comments on the pull request with links.
- `destroy` removes the folder when the pull request is merged or closed.
- `reap` removes previews of closed, deleted or idle pull requests.
- Preview alert rules go only to a preview contact point, or are paused.
  Recording rules are always paused. Rules are also paused when Grafana
  sends alerts to an external Alertmanager.
- Reads dashboard JSON, dashboard exports, `dashboard.grafana.app` v0 and
  v1 resources, alert rule provisioning files and provisioning API JSON.
- GitHub Action that downloads a release binary, for Linux, macOS and
  Windows on amd64 and arm64.
