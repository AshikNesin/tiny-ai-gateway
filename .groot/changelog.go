package main

import (
	"regexp"
	"strings"
)

var changelogHeading = regexp.MustCompile(`^##\s+v?(\d+\.\d+\.\d+[^\s]*)`)

// changelogBetween returns the sections of groot-go's CHANGELOG.md for
// versions after from, up to and including to. A section starts at a
// "## 1.2.3" heading (anything after the version is ignored).
func changelogBetween(changelog []byte, from, to string) string {
	var out []string
	keep := false
	for _, line := range strings.Split(string(changelog), "\n") {
		if m := changelogHeading.FindStringSubmatch(line); m != nil {
			v := m[1]
			keep = compareVersions(v, from) > 0 && (to == "" || compareVersions(v, to) <= 0)
		} else if strings.HasPrefix(line, "# ") {
			keep = false
		}
		if keep {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
