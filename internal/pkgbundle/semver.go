package pkgbundle

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// SemVer represents a parsed Semantic Versioning 2.0.0 version (major.minor.patch[-prerelease][+build]).
type SemVer struct {
	Major      int
	Minor      int
	Patch      int
	PreRelease string
	Build      string
}

var semVerRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?$`)

// ParseSemVer parses a strict SemVer 2.0.0 string (optional leading "v").
func ParseSemVer(raw string) (SemVer, error) {
	s := strings.TrimSpace(raw)
	m := semVerRe.FindStringSubmatch(s)
	if len(m) == 0 {
		return SemVer{}, fmt.Errorf("invalid semantic version %q (expected MAJOR.MINOR.PATCH)", raw)
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return SemVer{
		Major:      maj,
		Minor:      min,
		Patch:      pat,
		PreRelease: m[4],
		Build:      m[5],
	}, nil
}

// String renders v in canonical MAJOR.MINOR.PATCH[-prerelease] form.
func (v SemVer) String() string {
	base := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.PreRelease != "" {
		base += "-" + v.PreRelease
	}
	if v.Build != "" {
		base += "+" + v.Build
	}
	return base
}

// Compare returns -1 if v < other, 0 if equal (ignoring build metadata per SemVer 2.0.0), and +1 if v > other.
func (v SemVer) Compare(other SemVer) int {
	if v.Major != other.Major {
		return cmpInt(v.Major, other.Major)
	}
	if v.Minor != other.Minor {
		return cmpInt(v.Minor, other.Minor)
	}
	if v.Patch != other.Patch {
		return cmpInt(v.Patch, other.Patch)
	}
	if v.PreRelease == other.PreRelease {
		return 0
	}
	if v.PreRelease == "" {
		return 1 // release > prerelease
	}
	if other.PreRelease == "" {
		return -1
	}
	aParts := strings.Split(v.PreRelease, ".")
	bParts := strings.Split(other.PreRelease, ".")
	for i := 0; i < len(aParts) && i < len(bParts); i++ {
		if aParts[i] == bParts[i] {
			continue
		}
		ai, aErr := strconv.Atoi(aParts[i])
		bi, bErr := strconv.Atoi(bParts[i])
		switch {
		case aErr == nil && bErr == nil:
			return cmpInt(ai, bi)
		case aErr == nil:
			return -1 // numeric identifiers always have lower precedence than non-numeric
		case bErr == nil:
			return 1
		default:
			if aParts[i] < bParts[i] {
				return -1
			}
			return 1
		}
	}
	return cmpInt(len(aParts), len(bParts))
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// VersionRange is a parsed SemVer constraint supporting exact ("1.2.3"), caret ("^1.2.0"),
// tilde ("~1.2.0"), comparators (">=1.0.0 <2.0.0", "<=2.0.0", ">1.0.0"), wildcard ("*"),
// and comma/space-separated AND conjunctions.
type VersionRange struct {
	Raw    string
	checks []func(SemVer) bool
}

// ParseVersionRange parses a SemVer constraint expression.
func ParseVersionRange(raw string) (VersionRange, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "*" {
		return VersionRange{Raw: "*"}, nil
	}
	normalized := strings.ReplaceAll(trimmed, ",", " ")
	tokens := strings.Fields(normalized)
	vr := VersionRange{Raw: trimmed}
	for _, tok := range tokens {
		if tok == "*" {
			continue
		}
		fn, err := parseComparator(tok)
		if err != nil {
			return VersionRange{}, fmt.Errorf("invalid version range %q: %w", raw, err)
		}
		vr.checks = append(vr.checks, fn)
	}
	return vr, nil
}

// Matches reports whether v satisfies all clauses in r.
func (r VersionRange) Matches(v SemVer) bool {
	for _, fn := range r.checks {
		if !fn(v) {
			return false
		}
	}
	return true
}

func parseComparator(tok string) (func(SemVer) bool, error) {
	switch {
	case strings.HasPrefix(tok, "^"):
		base, err := ParseSemVer(strings.TrimPrefix(tok, "^"))
		if err != nil {
			return nil, err
		}
		var upper SemVer
		switch {
		case base.Major > 0:
			upper = SemVer{Major: base.Major + 1}
		case base.Minor > 0:
			upper = SemVer{Minor: base.Minor + 1}
		default:
			upper = SemVer{Patch: base.Patch + 1}
		}
		return func(v SemVer) bool {
			return v.Compare(base) >= 0 && v.Compare(upper) < 0
		}, nil
	case strings.HasPrefix(tok, "~"):
		base, err := ParseSemVer(strings.TrimPrefix(tok, "~"))
		if err != nil {
			return nil, err
		}
		upper := SemVer{Major: base.Major, Minor: base.Minor + 1}
		return func(v SemVer) bool {
			return v.Compare(base) >= 0 && v.Compare(upper) < 0
		}, nil
	case strings.HasPrefix(tok, ">="):
		base, err := ParseSemVer(strings.TrimPrefix(tok, ">="))
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) >= 0 }, nil
	case strings.HasPrefix(tok, "<="):
		base, err := ParseSemVer(strings.TrimPrefix(tok, "<="))
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) <= 0 }, nil
	case strings.HasPrefix(tok, ">"):
		base, err := ParseSemVer(strings.TrimPrefix(tok, ">"))
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) > 0 }, nil
	case strings.HasPrefix(tok, "<"):
		base, err := ParseSemVer(strings.TrimPrefix(tok, "<"))
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) < 0 }, nil
	case strings.HasPrefix(tok, "="):
		base, err := ParseSemVer(strings.TrimPrefix(tok, "="))
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) == 0 }, nil
	default:
		base, err := ParseSemVer(tok)
		if err != nil {
			return nil, err
		}
		return func(v SemVer) bool { return v.Compare(base) == 0 }, nil
	}
}
