package main

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/unorig-username/grafana-pr-preview/internal/preview"
)

func TestSelectFiles(t *testing.T) {
	files := []string{"dashboards/a.json", "dashboards/sub/b.json", "alerting/rules.yaml", "alerting/rules.yml", "README.md", "package.json", "dashboards-old/c.json", ".github/workflows/ci.yml"}
	for paths, want := range map[string][]string{
		"":                      {"dashboards/a.json", "dashboards/sub/b.json", "alerting/rules.yaml", "alerting/rules.yml", "package.json", "dashboards-old/c.json", ".github/workflows/ci.yml"},
		"dashboards/ alerting":  {"dashboards/a.json", "dashboards/sub/b.json", "alerting/rules.yaml", "alerting/rules.yml"},
		"./alerting/rules.yaml": {"alerting/rules.yaml"},
		"alerting/*.yml":        {"alerting/rules.yml"},
		"README.md":             nil,
		". dashboards":          {"dashboards/a.json", "dashboards/sub/b.json", "alerting/rules.yaml", "alerting/rules.yml", "package.json", "dashboards-old/c.json", ".github/workflows/ci.yml"},
	} {
		if got := selectFiles(files, paths); !reflect.DeepEqual(got, want) {
			t.Errorf("selectFiles(%q) = %q, want %q", paths, got, want)
		}
	}
}

func TestOwns(t *testing.T) {
	for title, want := range map[string]bool{
		"acme/obs #7":            true,
		"acme/obs #7: Fix it":    true,
		"ACME/Obs #7: case":      true,
		"acme/obs #70: other PR": false,
		"acme/obsx #7":           false,
		"other/repo #7: x":       false,
		"acme/obs":               false,
	} {
		if got := owns(preview.Folder{Title: title}, "acme/obs", 7); got != want {
			t.Errorf("owns(%q) = %v, want %v", title, got, want)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	env := map[string]string{"GRAFANA_URL": "http://g", "GRAFANA_TOKEN": "t", "GITHUB_REPOSITORY": "acme/obs"}
	for _, tc := range []struct {
		args []string
		env  map[string]string
		code int
		want string
	}{
		{nil, env, 2, "Usage"},
		{[]string{"launch"}, env, 2, `unknown command "launch"`},
		{[]string{"version"}, env, 0, "grafana-pr-preview dev"},
		{[]string{"deploy", "--pr", "7"}, map[string]string{}, 2, "set GRAFANA_URL and GRAFANA_TOKEN"},
		{[]string{"deploy", "--pr", "7"}, map[string]string{"GRAFANA_URL": "x", "GRAFANA_TOKEN": "t"}, 2, "owner/name"},
		{[]string{"deploy"}, env, 2, "--pr is required"},
		{[]string{"deploy", "--pr", "7"}, env, 2, "deploy needs FILE arguments or GITHUB_TOKEN"},
		{[]string{"reap"}, env, 2, "reap needs GITHUB_TOKEN"},
		{[]string{"deploy", "--bogus"}, env, 2, "flag provided but not defined"},
	} {
		var out, errb bytes.Buffer
		code := run(context.Background(), tc.args, func(k string) string { return tc.env[k] }, &out, &errb, time.Now)
		if code != tc.code || !strings.Contains(out.String()+errb.String(), tc.want) {
			t.Errorf("run(%q) = %d, output %q; want %d and %q", tc.args, code, out.String()+errb.String(), tc.code, tc.want)
		}
	}
}
