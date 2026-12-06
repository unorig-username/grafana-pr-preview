package preview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v4"
)

// Dashboard is one dashboard model read from a file.
type Dashboard struct {
	Source string
	Model  map[string]any
}

// RuleGroup is one alert rule group read from a file.
type RuleGroup struct {
	Source   string
	Name     string
	Interval int64 // seconds
	Rules    []map[string]any
}

// Resources is what a set of files holds.
type Resources struct {
	Dashboards []Dashboard
	Groups     []RuleGroup
	Warnings   []string
}

// Empty reports whether there is nothing to preview.
func (r Resources) Empty() bool { return len(r.Dashboards) == 0 && len(r.Groups) == 0 }

// defaultInterval applies to rules from the API format, which carry no group interval.
const defaultInterval = 60

// Load reads dashboards and alert rules from JSON and YAML files. Files that
// hold neither (package.json, a workflow) are ignored. A file that can't be
// parsed becomes a warning rather than an error, since it may not be a
// Grafana file at all.
func Load(files []string) Resources {
	var r Resources
	for _, f := range files {
		docs, err := readDocs(f)
		if err != nil {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %v", f, err))
			continue
		}
		for _, d := range docs {
			r.add(f, d)
		}
	}
	return r
}

func readDocs(file string) ([]any, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(filepath.Ext(file)) {
	case ".json":
		var d any
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&d); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return []any{d}, nil
	case ".yaml", ".yml":
		var docs []any
		dec := yaml.NewDecoder(bytes.NewReader(b))
		for {
			var d any
			err := dec.Decode(&d)
			if errors.Is(err, io.EOF) {
				return docs, nil
			}
			if err != nil {
				return nil, fmt.Errorf("invalid YAML: %w", err)
			}
			docs = append(docs, d)
		}
	}
	return nil, nil
}

func (r *Resources) add(source string, doc any) {
	switch d := doc.(type) {
	case []any:
		rules := maps(d)
		if len(rules) > 0 && len(rules) == len(d) && all(rules, isRule) {
			r.addAPIRules(source, rules)
		}
	case map[string]any:
		api := str(d["apiVersion"])
		switch {
		case isRule(d):
			r.addAPIRules(source, []map[string]any{d})
		case d["groups"] != nil && isOne(d["apiVersion"]):
			r.addProvisioning(source, d)
		case isMap(d["dashboard"]):
			r.Dashboards = append(r.Dashboards, Dashboard{source, d["dashboard"].(map[string]any)})
		case strings.HasPrefix(api, "dashboard.grafana.app/"):
			r.addResource(source, api, d)
		case d["panels"] != nil || d["schemaVersion"] != nil:
			r.Dashboards = append(r.Dashboards, Dashboard{source, d})
		}
	}
}

// addResource reads a dashboard stored as a Grafana API resource, the format
// Git Sync writes. Only the classic model (v0 and v1) is supported.
func (r *Resources) addResource(source, api string, d map[string]any) {
	if strings.Contains(api, "/v2") {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %s dashboards aren't supported yet", source, api))
		return
	}
	spec, ok := d["spec"].(map[string]any)
	if !ok {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %s resource has no spec", source, api))
		return
	}
	m := clone(spec)
	if str(m["uid"]) == "" {
		if meta, ok := d["metadata"].(map[string]any); ok {
			m["uid"] = str(meta["name"])
		}
	}
	r.Dashboards = append(r.Dashboards, Dashboard{source, m})
}

// addProvisioning reads a file provisioning document (also what Grafana's
// alert rule export produces).
func (r *Resources) addProvisioning(source string, d map[string]any) {
	groups, _ := d["groups"].([]any)
	for i, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: groups[%d] is not a mapping", source, i))
			continue
		}
		rules := maps(gm["rules"])
		if len(rules) == 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: group %q has no rules", source, str(gm["name"])))
			continue
		}
		interval, err := seconds(gm["interval"])
		if err != nil {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: group %q: %v, using 1m", source, str(gm["name"]), err))
		}
		r.Groups = append(r.Groups, RuleGroup{Source: source, Name: str(gm["name"]), Interval: interval, Rules: rules})
	}
}

// addAPIRules reads rules in the provisioning API format, grouped by their
// folder and group.
func (r *Resources) addAPIRules(source string, rules []map[string]any) {
	index := map[string]int{}
	for _, rule := range rules {
		k := str(rule["folderUID"]) + "\x00" + str(rule["ruleGroup"])
		i, ok := index[k]
		if !ok {
			i = len(r.Groups)
			index[k] = i
			r.Groups = append(r.Groups, RuleGroup{Source: source, Name: str(rule["ruleGroup"]), Interval: defaultInterval})
		}
		r.Groups[i].Rules = append(r.Groups[i].Rules, rule)
	}
}

func isRule(m map[string]any) bool {
	_, hasData := m["data"].([]any)
	return hasData && (m["condition"] != nil || m["record"] != nil)
}

// isOne matches the provisioning file version, which is the number 1.
func isOne(v any) bool {
	switch n := v.(type) {
	case int:
		return n == 1
	case json.Number:
		return n.String() == "1"
	}
	return false
}

// seconds converts a group interval ("1m", "1h30m", "1d" or a number of
// seconds) to seconds. Missing means the default.
func seconds(v any) (int64, error) {
	switch n := v.(type) {
	case nil:
		return defaultInterval, nil
	case int:
		if n > 0 {
			return int64(n), nil
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i > 0 {
			return i, nil
		}
	case string:
		d, err := parseDuration(n)
		if err != nil {
			return defaultInterval, err
		}
		return int64(d / time.Second), nil
	}
	return defaultInterval, fmt.Errorf("interval %v is not a duration", v)
}

var units = map[string]time.Duration{
	"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour,
	"d": 24 * time.Hour, "w": 7 * 24 * time.Hour,
}

// parseDuration reads Prometheus-style durations, which allow d and w.
func parseDuration(s string) (time.Duration, error) {
	var total time.Duration
	rest := s
	for rest != "" {
		i := strings.IndexFunc(rest, func(r rune) bool { return !unicode.IsDigit(r) })
		if i <= 0 {
			return 0, fmt.Errorf("interval %q is not a duration", s)
		}
		n, err := strconv.Atoi(rest[:i])
		if err != nil {
			return 0, fmt.Errorf("interval %q is not a duration", s)
		}
		rest = rest[i:]
		j := strings.IndexFunc(rest, unicode.IsDigit)
		if j < 0 {
			j = len(rest)
		}
		unit, ok := units[rest[:j]]
		if !ok {
			return 0, fmt.Errorf("interval %q has an unknown unit", s)
		}
		total += time.Duration(n) * unit
		rest = rest[j:]
	}
	if total <= 0 {
		return 0, fmt.Errorf("interval %q is not a duration", s)
	}
	return total, nil
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func isMap(v any) bool { _, ok := v.(map[string]any); return ok }

func maps(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func all(ms []map[string]any, f func(map[string]any) bool) bool {
	for _, m := range ms {
		if !f(m) {
			return false
		}
	}
	return true
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
