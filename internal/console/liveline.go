package console

import "sync"

// LiveLine is a line of a styled terminal's output redrawn in place, the
// line a long wait shows to say something is happening. It is maestro's
// own. Drawing it writes raw text, styled already, so it never runs the
// formatter and may be drawn from any goroutine; Around takes it off the
// terminal while other output is written.
type LiveLine struct {
	mu    sync.Mutex
	out   Output
	text  string
	drawn bool
}

// NewLiveLine is a live line on out, nil unless out is a styled terminal.
func NewLiveLine(out Output) *LiveLine {
	if !IsStyledTerminal(out) {
		return nil
	}

	return &LiveLine{out: ErrorOutputOf(out)}
}

// Width is the widest text the line shows without wrapping.
func (l *LiveLine) Width() int { return max(Terminal{}.Width()-1, 0) }

// Draw shows text, styled and on a single line, in place of the line.
func (l *LiveLine) Draw(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text, l.drawn = text, true
	l.redraw()
}

// Clear takes the line off the terminal.
func (l *LiveLine) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.erase()
	l.text = ""
}

// Around runs write, which writes to the terminal, with the line taken off
// it, and draws the line again below what write wrote.
func (l *LiveLine) Around(write func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	drawn := l.drawn
	l.erase()
	write()
	if drawn {
		l.drawn = true
		l.redraw()
	}
}

func (l *LiveLine) redraw() {
	l.out.Write("\r"+l.text+"\x1b[K", false, OutputRaw)
}

func (l *LiveLine) erase() {
	if !l.drawn {
		return
	}
	l.out.Write("\r\x1b[K", false, OutputRaw)
	l.drawn = false
}
