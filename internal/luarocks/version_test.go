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

func TestLatestVersionSkipsDevelopmentVersions(t *testing.T) {
	if got := latestVersion([]string{"scm-1", "dev-1", "2.0-1", "1.0-1"}); got != "2.0-1" {
		t.Errorf("latestVersion = %q, want 2.0-1", got)
	}
	if got := latestVersion([]string{"scm-1", "dev-1"}); got != "scm-1" {
		t.Errorf("latestVersion = %q, want scm-1 when only development versions exist", got)
	}
}
