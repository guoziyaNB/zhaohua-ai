package updater

import (
	"strconv"
	"strings"
)

// CompareSemver compares two version strings using normalized semver rules:
//   - strips a single leading 'v'/'V'
//   - ignores '+build' metadata
//   - pads 3-part vs 4-part (or arbitrary length) numeric cores with zeros
//     so "2.2.0" == "2.2.0.0"
//   - orders prerelease identifiers per SemVer 2.0.0 ("2.2.0-beta.1" < "2.2.0")
//
// Returns -1 if a < b, 0 if a == b, and 1 if a > b.
func CompareSemver(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA && !okB {
		return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if !okA {
		return -1
	}
	if !okB {
		return 1
	}

	maxLen := len(pa.core)
	if len(pb.core) > maxLen {
		maxLen = len(pb.core)
	}
	for i := 0; i < maxLen; i++ {
		var ai, bi int64
		if i < len(pa.core) {
			ai = pa.core[i]
		}
		if i < len(pb.core) {
			bi = pb.core[i]
		}
		if ai < bi {
			return -1
		}
		if ai > bi {
			return 1
		}
	}

	return comparePrerelease(pa.pre, pb.pre)
}

type parsedSemver struct {
	core []int64
	pre  []string
}

func parseSemver(raw string) (parsedSemver, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedSemver{}, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if coreAndPre, _, hasBuild := strings.Cut(s, "+"); hasBuild {
		s = coreAndPre
	}
	coreStr, preStr, hasPre := strings.Cut(s, "-")
	if coreStr == "" {
		return parsedSemver{}, false
	}
	parts := strings.Split(coreStr, ".")
	core := make([]int64, len(parts))
	for i, part := range parts {
		if part == "" || !isAllDigits(part) {
			return parsedSemver{}, false
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return parsedSemver{}, false
		}
		core[i] = n
	}
	var pre []string
	if hasPre && preStr != "" {
		pre = strings.Split(preStr, ".")
	}
	return parsedSemver{core: core, pre: pre}, true
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	if len(a) == 0 {
		return 1
	}
	if len(b) == 0 {
		return -1
	}
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] == b[i] {
			continue
		}
		aNum := isAllDigits(a[i])
		bNum := isAllDigits(b[i])
		switch {
		case aNum && bNum:
			if c := compareNumericStrings(a[i], b[i]); c != 0 {
				return c
			}
		case aNum && !bNum:
			return -1
		case !aNum && bNum:
			return 1
		default:
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericStrings(a, b string) int {
	na := strings.TrimLeft(a, "0")
	nb := strings.TrimLeft(b, "0")
	if na == "" {
		na = "0"
	}
	if nb == "" {
		nb = "0"
	}
	if len(na) < len(nb) {
		return -1
	}
	if len(na) > len(nb) {
		return 1
	}
	return strings.Compare(na, nb)
}
