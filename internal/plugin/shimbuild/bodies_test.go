package shimbuild

import (
	"maps"
	"testing"
)

func TestMergeReviews(t *testing.T) {
	old := map[string]Review{
		`A::same`:    {Hash: "h1", Reviewed: "2.10.0"},
		`A::changed`: {Hash: "h2", Reviewed: "2.10.0"},
		`A::gone`:    {Hash: "h3", Reviewed: "2.10.0"},
		`A::pending`: {Hash: "h4", Reviewed: Unreviewed},
	}
	hashes := map[string]string{
		`A::same`:    "h1",
		`A::changed`: "h2'",
		`A::new`:     "h5",
		`A::pending`: "h4",
	}

	got := MergeReviews(old, hashes)
	want := map[string]Review{
		`A::same`:    {Hash: "h1", Reviewed: "2.10.0"},
		`A::changed`: {Hash: "h2'", Reviewed: Unreviewed},
		`A::new`:     {Hash: "h5", Reviewed: Unreviewed},
		`A::pending`: {Hash: "h4", Reviewed: Unreviewed},
	}
	if !maps.Equal(got, want) {
		t.Errorf("MergeReviews = %v, want %v", got, want)
	}
}

func TestReviews_RoundTrip(t *testing.T) {
	reviews := map[string]Review{
		`B\C::run`: {Hash: "ab", Reviewed: "2.11.4"},
		`A::x`:     {Hash: "cd", Reviewed: Unreviewed},
	}
	data := FormatReviews(reviews)
	if want := "A::x cd unreviewed\nB\\C::run ab 2.11.4\n"; string(data) != want {
		t.Errorf("FormatReviews = %q, want %q", data, want)
	}

	got, err := ParseReviews(data)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, reviews) {
		t.Errorf("ParseReviews(FormatReviews(r)) = %v, want %v", got, reviews)
	}
}

func TestParseReviews_Malformed(t *testing.T) {
	for _, data := range []string{
		"A::x ab\n",
		"Ax ab 2.11.4\n",
		"A::x ab 2.11.4\nA::x cd 2.11.4\n",
	} {
		if _, err := ParseReviews([]byte(data)); err == nil {
			t.Errorf("ParseReviews(%q): no error", data)
		}
	}
}

func TestMirroredBodies(t *testing.T) {
	hashes := map[string]string{`A::x`: "1", `A::y`: "2", `B::x`: "3"}
	got := MirroredBodies(hashes, map[string]bool{"A": true})
	if want := map[string]string{`A::x`: "1", `A::y`: "2"}; !maps.Equal(got, want) {
		t.Errorf("MirroredBodies = %v, want %v", got, want)
	}
}
