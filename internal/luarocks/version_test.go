package luarocks

import (
	"slices"
	"sort"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	// Each list is in descending order.
	tests := [][]string{
		{"3.1.0-1", "3.0.0-1", "3.0rc1-2", "3.0rc1-1", "2.0.2-6"},
		{"2.11-1", "2.10-1", "2.9-1", "2.8-2", "2.8-1"},
		{"dev-1", "scm-1", "1.0-1", "1.0beta1-1", "1.0alpha1-1"},
		{"1.0-2", "1.0-1"},
		// The revision only breaks a tie between equal versions.
		{"1.0.1-1", "1.0-2"},
		// A modifier is a component of its own, so 1.2rc1 is below 1.2 and above 1.1.
		{"1.2-1", "1.2rc2-1", "1.2rc1-1", "1.1-1"},
		{"3.0-1", "3.0rc2-1", "3.0rc1-2", "3.0rc1-1"},
		{"1.0dev-1", "1.0-1"},
	}
	for _, want := range tests {
		got := slices.Clone(want)
		slices.Reverse(got)
		sort.Slice(got, func(i, j int) bool { return compareVersions(got[i], got[j]) > 0 })
		if !slices.Equal(got, want) {
			t.Errorf("sorted = %v, want %v", got, want)
		}
	}
	if compareVersions("1.0-1", "1.0-1") != 0 {
		t.Error("equal versions do not compare equal")
	}
}

func TestIsDevVersion(t *testing.T) {
	for version, want := range map[string]bool{
		"scm-1": true, "dev-1": true, "cvs-1": true, "1.0dev-1": true, "1.0-scm-1": true,
		"1.0-1": false, "3.0rc1-2": false, "1.0beta1-1": false, "devel-1": true,
		"2026010100-1": false, "20251223100732-1": false,
	} {
		if got := isDevVersion(version); got != want {
			t.Errorf("isDevVersion(%q) = %v, want %v", version, got, want)
		}
	}
}

func TestRevisionsOnlyBreakTies(t *testing.T) {
	// Only one of the two has a revision, so they are not ordered by it.
	if got := compareVersions("1.0-5", "1.0"); got != 0 {
		t.Errorf("compareVersions(1.0-5, 1.0) = %d, want 0", got)
	}
	if got := compareVersions("2.0-1", "1.0-9"); got <= 0 {
		t.Errorf("compareVersions(2.0-1, 1.0-9) = %d, want positive", got)
	}
}

func TestLatestVersionSkipsDevelopmentVersions(t *testing.T) {
	if got := latestVersion([]string{"scm-1", "dev-1", "2.0-1", "1.0-1"}); got != "2.0-1" {
		t.Errorf("latestVersion = %q, want 2.0-1", got)
	}
	if got := latestVersion([]string{"1.0dev-1", "1.0-1", "0.9-1"}); got != "1.0-1" {
		t.Errorf("latestVersion = %q, want 1.0-1 and not the 1.0dev version above it", got)
	}
	if got := latestVersion([]string{"devel-1", "0.4.3-1"}); got != "0.4.3-1" {
		t.Errorf("latestVersion = %q, want 0.4.3-1 and not devel-1", got)
	}
	if got := latestVersion([]string{"2026010100-1", "2.0-1"}); got != "2026010100-1" {
		t.Errorf("latestVersion = %q, want the date version 2026010100-1", got)
	}
	if got := latestVersion([]string{"scm-1", "dev-1"}); got != "scm-1" {
		t.Errorf("latestVersion = %q, want scm-1 when only development versions exist", got)
	}
}
