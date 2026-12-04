package attendance_test

import (
	"iter"
	"slices"
	"testing"

	"momo-summit/internal/attendance"
)

// fourMembers returns a roster of four members with short fictional IDs.
func fourMembers() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "1", Index: 0},
		{UserID: "2", Index: 1},
		{UserID: "3", Index: 2},
		{UserID: "4", Index: 3},
	}}
}

// Every value of the attendance enumerations, for exhaustive tests.
var (
	allStatuses = []attendance.Status{
		"", attendance.StatusAsking, attendance.StatusDecided, attendance.StatusCompleted,
		attendance.StatusPostponed, attendance.StatusSkipped,
	}
	allSources = []attendance.Source{
		attendance.SourceManual, attendance.SourceWeeklyAuto, attendance.SourcePostponed, attendance.SourceLegacy,
	}
	timeChoices = []attendance.Choice{
		attendance.ChoiceT2200, attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2330,
	}
)

// mustDate parses a YYYY-MM-DD literal that the test knows to be valid.
func mustDate(t *testing.T, s string) attendance.Date {
	t.Helper()
	d, err := attendance.ParseDate(s)
	if err != nil {
		t.Fatalf("ParseDate(%q): %v", s, err)
	}
	return d
}

// mustWeekKey parses a YYYY-Www literal that the test knows to be valid.
func mustWeekKey(t *testing.T, s string) attendance.WeekKey {
	t.Helper()
	w, err := attendance.ParseWeekKey(s)
	if err != nil {
		t.Fatalf("ParseWeekKey(%q): %v", s, err)
	}
	return w
}

// permutations yields every ordering of s exactly once (Heap's algorithm).
// The yielded slice is reused, so callers must not keep it.
func permutations[T any](s []T) iter.Seq[[]T] {
	return func(yield func([]T) bool) {
		p := slices.Clone(s)
		var permute func(k int) bool
		permute = func(k int) bool {
			if k <= 1 {
				return yield(p)
			}
			for i := range k - 1 {
				if !permute(k - 1) {
					return false
				}
				if k%2 == 0 {
					p[i], p[k-1] = p[k-1], p[i]
				} else {
					p[0], p[k-1] = p[k-1], p[0]
				}
			}
			return permute(k - 1)
		}
		permute(len(p))
	}
}

func TestPermutationsYieldsEveryOrderOnce(t *testing.T) {
	t.Parallel()

	for n := range 6 {
		seen := make(map[string]bool)
		for p := range permutations([]byte("abcde")[:n]) {
			if seen[string(p)] {
				t.Fatalf("permutations of %d items yielded %q twice", n, p)
			}
			seen[string(p)] = true
		}
		want := 1
		for k := 2; k <= n; k++ {
			want *= k
		}
		if len(seen) != want {
			t.Fatalf("permutations of %d items yielded %d orders, want %d", n, len(seen), want)
		}
	}
}
