package ui

import (
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// Activity is a wait in progress as a live line shows it: what is being
// done, how far it got, for how long, and the step in hand.
type Activity struct {
	// Title is what is being done.
	Title string
	// Done is the steps done of Total; with no Total the steps are not
	// counted.
	Done, Total int
	// Step is the step in hand, if any.
	Step string
	// Elapsed is how long it has been going.
	Elapsed time.Duration
	// Frame is the spinner's frame, which goes on turning while nothing
	// else moves.
	Frame int
}

// spinnerFrames are the frames of the spinner, as Unicode and as ASCII.
var spinnerFrames = [2][]string{
	{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"},
	{"|", "/", "-", "\\"},
}

// activityBarWidth is the cells of an activity's bar.
const activityBarWidth = 20

// Line is the activity as a line of styled text at most width cells wide.
func (a Activity) Line(width int) string {
	frames := spinnerFrames[1]
	if unicodeConsole() {
		frames = spinnerFrames[0]
	}
	parts := []string{RoleAccent.Styled(frames[a.Frame%len(frames)]), RoleEmphasis.Styled(a.Title)}
	if a.Total > 0 {
		parts = append(parts, activityBar(a.Done, a.Total), strconv.Itoa(a.Done)+"/"+strconv.Itoa(a.Total))
	}
	parts = append(parts, RoleMuted.Styled(a.Elapsed.Truncate(100*time.Millisecond).String()))
	if a.Step != "" {
		parts = append(parts, RoleMuted.Styled(a.Step))
	}

	return lipgloss.NewStyle().MaxWidth(width).Render(strings.Join(parts, " "))
}

// activityBar is a bar done done of total.
func activityBar(done, total int) string {
	filled := min(done, total) * activityBarWidth / total
	bar := RoleSuccess.Styled(strings.Repeat(GlyphBarDone.String(), filled))
	if filled == activityBarWidth {
		return bar
	}

	return bar + RoleSuccess.Styled(GlyphBarHead.String()) + RoleMuted.Styled(strings.Repeat(GlyphBarTodo.String(), activityBarWidth-filled-1))
}
