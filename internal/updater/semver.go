package updater

import (
	"strconv"
	"strings"
)

// SemVer represents a parsed semantic version tag (e.g. v1.18.2 or 1.27.0-rc1).
type SemVer struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
	PrefixV    bool
	Raw        string
}

// ParseSemVer parses a tag into a SemVer struct. Non-SemVer tags (like "latest") return false.
func ParseSemVer(tag string) (SemVer, bool) {
	raw := strings.TrimSpace(tag)
	if raw == "" {
		return SemVer{}, false
	}
	s := raw
	prefixV := false
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		prefixV = s[0] == 'v'
		s = s[1:]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return SemVer{}, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return SemVer{}, false
	}
	return SemVer{
		Major:      maj,
		Minor:      min,
		Patch:      pat,
		Prerelease: pre,
		PrefixV:    prefixV,
		Raw:        raw,
	}, true
}

// CompareSemVer compares two SemVer values (-1 if a < b, 0 if equal, 1 if a > b).
func CompareSemVer(a, b SemVer) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	if a.Prerelease == b.Prerelease {
		return 0
	}
	if a.Prerelease == "" {
		return 1
	}
	if b.Prerelease == "" {
		return -1
	}
	if a.Prerelease < b.Prerelease {
		return -1
	}
	return 1
}

// SelectNextTag chooses the highest eligible tag according to strategy ("same_tag", "semver_patch", "semver_minor").
func SelectNextTag(currentTag string, availableTags []string, strategy string, allowPrerelease bool) string {
	strategy = strings.ToLower(strings.TrimSpace(strategy))
	if strategy == "" || strategy == "same_tag" {
		return currentTag
	}
	cur, ok := ParseSemVer(currentTag)
	if !ok {
		return currentTag
	}

	best := cur
	bestTag := currentTag
	for _, candRaw := range availableTags {
		cand, cOK := ParseSemVer(candRaw)
		if !cOK {
			continue
		}
		if cand.Prerelease != "" && !allowPrerelease {
			continue
		}
		if cand.Major != cur.Major {
			continue
		}
		switch strategy {
		case "semver_patch":
			if cand.Minor != cur.Minor {
				continue
			}
		case "semver_minor":
			if cand.Minor < cur.Minor {
				continue
			}
		default:
			continue
		}
		if CompareSemVer(cand, best) > 0 {
			best = cand
			bestTag = cand.Raw
		}
	}
	return bestTag
}
