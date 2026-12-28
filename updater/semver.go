// Package updater implements zero-hardcoded-source update checking with
// support for Chaka JSON manifests, GitHub Releases API JSON, silent feed
// migration, fallback mirrors, and optional minimum-version enforcement.
package updater

import (
	"strconv"
	"strings"
)

// Semver represents a parsed semantic version with optional dot-separated prerelease.
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease []string
}

// ParseVersion parses strings like "0.2.0", "v0.2.0", "1.4", or "1.2.3-rc.1+build.9".
func ParseVersion(raw string) (Semver, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Semver{}, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var pre []string
	if i := strings.IndexByte(s, '-'); i >= 0 {
		preStr := strings.TrimSpace(s[i+1:])
		if preStr == "" {
			return Semver{}, false
		}
		pre = strings.Split(preStr, ".")
		for _, part := range pre {
			if part == "" {
				return Semver{}, false
			}
		}
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return Semver{}, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return Semver{}, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return Semver{}, false
	}
	patch := 0
	if len(parts) == 3 {
		patch, err = strconv.Atoi(parts[2])
		if err != nil || patch < 0 {
			return Semver{}, false
		}
	}
	return Semver{Major: major, Minor: minor, Patch: patch, Prerelease: pre}, true
}

// CompareVersions compares two semantic versions and returns -1, 0, or +1.
func CompareVersions(a, b string) (int, bool) {
	va, okA := ParseVersion(a)
	vb, okB := ParseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	if va.Major != vb.Major {
		if va.Major < vb.Major {
			return -1, true
		}
		return 1, true
	}
	if va.Minor != vb.Minor {
		if va.Minor < vb.Minor {
			return -1, true
		}
		return 1, true
	}
	if va.Patch != vb.Patch {
		if va.Patch < vb.Patch {
			return -1, true
		}
		return 1, true
	}
	if len(va.Prerelease) == 0 && len(vb.Prerelease) == 0 {
		return 0, true
	}
	if len(va.Prerelease) == 0 {
		return 1, true
	}
	if len(vb.Prerelease) == 0 {
		return -1, true
	}
	minLen := len(va.Prerelease)
	if len(vb.Prerelease) < minLen {
		minLen = len(vb.Prerelease)
	}
	for i := 0; i < minLen; i++ {
		pa, pb := va.Prerelease[i], vb.Prerelease[i]
		if pa == pb {
			continue
		}
		na, errA := strconv.Atoi(pa)
		nb, errB := strconv.Atoi(pb)
		switch {
		case errA == nil && errB == nil:
			if na < nb {
				return -1, true
			}
			return 1, true
		case errA == nil:
			return -1, true
		case errB == nil:
			return 1, true
		default:
			if pa < pb {
				return -1, true
			}
			return 1, true
		}
	}
	if len(va.Prerelease) < len(vb.Prerelease) {
		return -1, true
	}
	if len(va.Prerelease) > len(vb.Prerelease) {
		return 1, true
	}
	return 0, true
}

// MaxVersion returns the stricter (higher) valid semantic version between a and b.
func MaxVersion(a, b string) string {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	_, okA := ParseVersion(ta)
	_, okB := ParseVersion(tb)
	switch {
	case okA && okB:
		if cmp, ok := CompareVersions(ta, tb); ok && cmp < 0 {
			return tb
		}
		return ta
	case okA:
		return ta
	case okB:
		return tb
	default:
		return ""
	}
}
