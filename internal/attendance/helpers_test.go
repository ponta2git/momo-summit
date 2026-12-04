package attendance_test

import (
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

// assertFields fails unless got and want, values of one struct type, agree
// on every field, the unused zero ones included. It names each differing
// field with both values.
func assertFields[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if diffs := fieldDiffs("", reflect.ValueOf(got), reflect.ValueOf(want)); len(diffs) > 0 {
		t.Fatalf("%s:\n\t%s", what, strings.Join(diffs, "\n\t"))
	}
}

// sameFields reports whether a and b agree on every field, as assertFields
// checks.
func sameFields[T any](a, b T) bool {
	return len(fieldDiffs("", reflect.ValueOf(a), reflect.ValueOf(b))) == 0
}

// fieldDiffs describes each field where got and want differ, descending
// into nested structs so that only the differing leaf is named.
func fieldDiffs(prefix string, got, want reflect.Value) []string {
	var diffs []string
	for i := range got.NumField() {
		name := prefix + got.Type().Field(i).Name
		g, w := got.Field(i), want.Field(i)
		if sameValue(g, w) {
			continue
		}
		if gs, ws, ok := nestedStructs(g, w); ok {
			diffs = append(diffs, fieldDiffs(name+".", gs, ws)...)
			continue
		}
		diffs = append(diffs, fmt.Sprintf("%s = %s, want %s", name, showValue(g), showValue(w)))
	}
	return diffs
}

// nestedStructs returns the structs g and w hold when both are, or both
// point to, structs whose fields are all exported.
func nestedStructs(g, w reflect.Value) (gs, ws reflect.Value, ok bool) {
	if g.Kind() == reflect.Pointer {
		if g.IsNil() || w.IsNil() {
			return g, w, false
		}
		g, w = g.Elem(), w.Elem()
	}
	return g, w, g.Kind() == reflect.Struct && exportedOnly(g.Type())
}

// sameValue compares instants with time.Time.Equal, so the location they
// were built in does not matter. Pointers compare by what they point to, and
// a nil slice equals an empty one.
func sameValue(a, b reflect.Value) bool {
	if a, ok := a.Interface().(time.Time); ok {
		b, ok := b.Interface().(time.Time)
		return ok && a.Equal(b)
	}
	if a.Kind() == reflect.Pointer {
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return sameValue(a.Elem(), b.Elem())
	}
	if a.Kind() == reflect.Slice {
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !sameValue(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	}
	if a.Kind() == reflect.Struct && exportedOnly(a.Type()) {
		return len(fieldDiffs("", a, b)) == 0
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

func exportedOnly(t reflect.Type) bool {
	for i := range t.NumField() {
		if !t.Field(i).IsExported() {
			return false
		}
	}
	return true
}

// showValue prints v with what its pointers point to, field names included.
func showValue(v reflect.Value) string {
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
		return "&" + showValue(v.Elem())
	case v.Kind() == reflect.Slice && !v.IsNil():
		elems := make([]string, v.Len())
		for i := range elems {
			elems[i] = showValue(v.Index(i))
		}
		return "[" + strings.Join(elems, " ") + "]"
	case v.Kind() == reflect.Struct && exportedOnly(v.Type()):
		fields := make([]string, v.NumField())
		for i := range fields {
			fields[i] = v.Type().Field(i).Name + ":" + showValue(v.Field(i))
		}
		return "{" + strings.Join(fields, " ") + "}"
	}
	return fmt.Sprintf("%v", v.Interface())
}

func TestSameFields(t *testing.T) {
	t.Parallel()

	instant := time.Date(2026, time.November, 27, 21, 30, 0, 0, attendance.JST)
	other := instant.Add(time.Nanosecond)
	base := attendance.NoticePayload{Kind: attendance.NoticeKindDecided, StartAt: &instant}
	tests := []struct {
		name string
		a, b attendance.NoticePayload
		want bool
	}{
		{"same instant in another location", base, attendance.NoticePayload{Kind: attendance.NoticeKindDecided, StartAt: new(instant.UTC())}, true},
		{"another instant", base, attendance.NoticePayload{Kind: attendance.NoticeKindDecided, StartAt: &other}, false},
		{"nil pointer", base, attendance.NoticePayload{Kind: attendance.NoticeKindDecided}, false},
		{"nil and empty slice", attendance.NoticePayload{}, attendance.NoticePayload{Participants: []attendance.NoticeParticipant{}}, true},
		{"nested field", attendance.NoticePayload{Participants: []attendance.NoticeParticipant{{MemberID: "1"}}}, attendance.NoticePayload{Participants: []attendance.NoticeParticipant{{MemberID: "2"}}}, false},
		{"plain field", base, attendance.NoticePayload{Kind: attendance.NoticeKindReminder, StartAt: &instant}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sameFields(tc.a, tc.b); got != tc.want {
				t.Fatalf("sameFields = %t, want %t", got, tc.want)
			}
		})
	}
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
