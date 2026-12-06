// Package preview turns dashboards and alert rules from a pull request into
// a throwaway copy in Grafana: one folder per PR, with uids and titles that
// can't collide with the real ones.
package preview

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Grafana uids are at most 40 characters of letters, digits, - and _.
const maxUID = 40

var badUIDChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// RepoKey is a short, stable id for a repository, so several repositories can
// share one Grafana without their previews colliding. Folder titles name the
// repository too, so a rare key collision is caught before anything is deleted.
func RepoKey(repo string) string {
	return shortHash(strings.ToLower(repo))[:8]
}

// FolderUID is the preview folder for one pull request.
func FolderUID(key string, pr int) string { return fmt.Sprintf("pr-%s-%d", key, pr) }

// FolderPR returns the pull request number of a folder made by FolderUID with
// the same repo key, and false for any other folder.
func FolderPR(key, uid string) (int, bool) {
	rest, ok := strings.CutPrefix(uid, "pr-"+key+"-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n > 0 && strconv.Itoa(n) == rest
}

// UID derives a preview uid from the original uid of a dashboard or rule.
// Too-long results are cut and given a hash of the whole, so two long uids
// that share a start still differ.
func UID(key string, pr int, orig string) string {
	full := fmt.Sprintf("%s-%d-%s", key, pr, orig)
	u := badUIDChars.ReplaceAllString(full, "-")
	if len(u) <= maxUID && u == full {
		return u
	}
	if len(u) > maxUID-9 {
		u = u[:maxUID-9]
	}
	return u + "-" + shortHash(full)[:8]
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
