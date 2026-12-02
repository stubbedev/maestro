package ui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

func TestActivity_Line(t *testing.T) {
	a := Activity{Title: "Looking up", Done: 1, Total: 4, Step: "a/a", Elapsed: 1234 * time.Millisecond}
	line := a.Line(200)
	for _, want := range []string{RoleEmphasis.Styled("Looking up"), "1/4", RoleMuted.Styled("1.2s"), RoleMuted.Styled("a/a"), RoleSuccess.Styled(GlyphBarHead.String())} {
		if !strings.Contains(line, want) {
			t.Errorf("Line = %q, want it to contain %q", line, want)
		}
	}

	a.Frame++
	if a.Line(200) == line {
		t.Error("the spinner does not turn from one frame to the next")
	}

	uncounted := Activity{Title: "Resolving"}.Line(200)
	if strings.Contains(uncounted, "/") || strings.Contains(uncounted, GlyphBarHead.String()) {
		t.Errorf("Line = %q, want no bar or count when the steps are not counted", uncounted)
	}

	if done := (Activity{Title: "t", Done: 4, Total: 4}).Line(200); strings.Contains(done, GlyphBarHead.String()) {
		t.Errorf("Line = %q, want a full bar without a head", done)
	}

	long := Activity{Title: "Looking up", Step: strings.Repeat("x", 100)}.Line(30)
	if w := lipgloss.Width(long); w > 30 {
		t.Errorf("Line(30) is %d cells wide: %q", w, long)
	}
}
