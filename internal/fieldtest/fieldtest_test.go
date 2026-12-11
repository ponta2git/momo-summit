package fieldtest

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

type item struct {
	ID string
	At time.Time
}

// day has unexported fields, so it is compared whole.
type day struct{ y, m, d int }

type record struct {
	Name  string
	At    *time.Time
	Items []item
	Inner *item
	Day   day
}

// TestDiff pins which values agree and the message naming each differing
// leaf, for each rule Diff documents.
func TestDiff(t *testing.T) {
	t.Parallel()
	jst := time.FixedZone("JST", 9*60*60)
	instant := time.Date(2026, time.November, 27, 21, 30, 0, 0, jst)
	later := instant.Add(time.Nanosecond)
	base := record{Name: "a", At: &instant, Items: []item{{ID: "1", At: instant}}, Inner: &item{ID: "x"}, Day: day{2026, 11, 27}}
	with := func(edit func(*record)) record {
		r := base
		r.Items = slices.Clone(base.Items)
		edit(&r)
		return r
	}

	tests := []struct {
		name string
		got  record
		want []string
	}{
		{"identical", base, nil},
		{"same instant in another location", with(func(r *record) { r.At = new(instant.UTC()) }), nil},
		{"same instant inside a slice", with(func(r *record) { r.Items[0].At = instant.UTC() }), nil},
		{"plain field", with(func(r *record) { r.Name = "b" }), []string{"Name = b, want a"}},
		{"another instant", with(func(r *record) { r.At = &later }), []string{fmt.Sprintf("At = &%v, want &%v", later, instant)}},
		{"nil pointer", with(func(r *record) { r.At = nil }), []string{fmt.Sprintf("At = <nil>, want &%v", instant)}},
		{"slice element field", with(func(r *record) { r.Items[0].ID = "2" }), []string{"Items[0].ID = 2, want 1"}},
		{"slice length", with(func(r *record) { r.Items = nil }), []string{fmt.Sprintf("Items = [], want [{ID:1 At:%v}]", instant)}},
		{"field behind a pointer", with(func(r *record) { r.Inner = &item{ID: "y"} }), []string{"Inner.ID = y, want x"}},
		{"struct with unexported fields", with(func(r *record) { r.Day = day{2026, 11, 28} }), []string{"Day = {2026 11 28}, want {2026 11 27}"}},
		{
			"every differing leaf",
			with(func(r *record) { r.Name, r.Items[0].ID = "b", "2" }),
			[]string{"Name = b, want a", "Items[0].ID = 2, want 1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Diff(tc.got, base)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Diff = %q, want %q", got, tc.want)
			}
			if want := len(tc.want) == 0; Equal(tc.got, base) != want {
				t.Fatalf("Equal = %t, want %t", !want, want)
			}
		})
	}
}

// TestDiffTopLevel checks values that are not structs: pointers to structs
// descend like fields, and other values are named "value".
func TestDiffTopLevel(t *testing.T) {
	t.Parallel()
	if got := Diff(&item{ID: "1"}, &item{ID: "2"}); !slices.Equal(got, []string{"ID = 1, want 2"}) {
		t.Errorf("Diff(*item) = %q", got)
	}
	if got := Diff[*item](nil, &item{ID: "2"}); !slices.Equal(got, []string{"value = <nil>, want &{ID:2 At:0001-01-01 00:00:00 +0000 UTC}"}) {
		t.Errorf("Diff(nil *item) = %q", got)
	}
	if got := Diff([]string{}, nil); got != nil {
		t.Errorf("Diff(empty, nil slice) = %q, want none", got)
	}
	if got := Diff(3, 4); !slices.Equal(got, []string{"value = 3, want 4"}) {
		t.Errorf("Diff(3, 4) = %q", got)
	}
}
