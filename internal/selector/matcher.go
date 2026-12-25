package selector

import (
	"fmt"
	"regexp"
	"strings"
)

// Spec is an evaluated block selector with concrete type and label patterns.
type Spec struct {
	Type   string
	Labels []string
}

// IsWildcard reports whether a single pattern uses glob wildcards (*, ?) or regex (/.../).
func IsWildcard(pattern string) bool {
	if len(pattern) >= 2 && pattern[0] == '/' && pattern[len(pattern)-1] == '/' {
		return true
	}
	return strings.ContainsAny(pattern, "*?")
}

// IsWildcard reports whether any part of the selector uses wildcards or regex.
func (s Spec) IsWildcard() bool {
	if IsWildcard(s.Type) {
		return true
	}
	for _, l := range s.Labels {
		if IsWildcard(l) {
			return true
		}
	}
	return false
}

// String formats the selector for diagnostics and audit paths.
func (s Spec) String() string {
	if len(s.Labels) == 0 {
		return s.Type
	}
	parts := make([]string, 0, 1+len(s.Labels))
	parts = append(parts, s.Type)
	for _, l := range s.Labels {
		parts = append(parts, fmt.Sprintf("%q", l))
	}
	return strings.Join(parts, " ")
}

// Match checks whether a block with the given type and labels matches this Spec.
func (s Spec) Match(blockType string, blockLabels []string) (bool, error) {
	if len(s.Labels) != len(blockLabels) {
		return false, nil
	}
	ok, err := MatchPattern(s.Type, blockType)
	if err != nil || !ok {
		return false, err
	}
	for i, pat := range s.Labels {
		ok, err := MatchPattern(pat, blockLabels[i])
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// MatchPattern matches value against pattern.
// Patterns enclosed in slashes (/.../) are evaluated as Go regular expressions.
// Patterns containing '*' or '?' are evaluated as globs ('*' matches any sequence of runes,
// '?' matches any single rune). All other patterns require exact string equality.
func MatchPattern(pattern, value string) (bool, error) {
	if len(pattern) >= 2 && pattern[0] == '/' && pattern[len(pattern)-1] == '/' {
		re, err := regexp.Compile(pattern[1 : len(pattern)-1])
		if err != nil {
			return false, fmt.Errorf("invalid regex selector %q: %w", pattern, err)
		}
		return re.MatchString(value), nil
	}
	if strings.ContainsAny(pattern, "*?") {
		return globMatch([]rune(pattern), []rune(value)), nil
	}
	return pattern == value, nil
}

func globMatch(pat, str []rune) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(str) {
		if pi < len(pat) && (pat[pi] == '?' || pat[pi] == str[si]) {
			pi++
			si++
		} else if pi < len(pat) && pat[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}
