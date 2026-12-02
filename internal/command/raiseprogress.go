package command

import (
	"sync"
	"time"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/ui"
	"github.com/stubbedev/maestro/internal/util"
)

// raisePhase shows a phase of raise on stderr. On a styled terminal it is
// a live line, a spinner turning while the phase waits, with the phase's
// title, how far it got, the time it took so far and the step in hand,
// replaced by the phase's outcome when it ends; elsewhere it is the
// phase's title and the steps worth a line, one per line.
type raisePhase struct {
	io   io.IO
	live *console.LiveLine

	mu       sync.Mutex
	activity ui.Activity
	started  time.Time

	stopping chan struct{}
	ticking  sync.WaitGroup
	stopOnce sync.Once
}

// raisePhaseTick is how often a phase's live line is drawn again.
const raisePhaseTick = 100 * time.Millisecond

// startPhase starts a phase titled title of steps steps (0: not counted).
// The caller stops it, deferring stop at once so that no way out of the
// phase leaves its line turning.
func startPhase(cio io.IO, title string, steps int) *raisePhase {
	p := &raisePhase{io: cio}
	live := liveLineOf(cio)
	if live == nil {
		cio.WriteError(ui.RoleSuccess.Wrap(title), true, io.Normal)

		return p
	}

	p.live = live
	p.activity = ui.Activity{Title: title, Total: steps}
	p.started = time.Now()
	p.stopping = make(chan struct{})
	p.draw()
	p.ticking.Go(p.tick)

	return p
}

// liveLineOf is cio's live line, nil when cio has none or runs on CI,
// whose log keeps every redraw.
func liveLineOf(cio io.IO) *console.LiveLine {
	lines, ok := cio.(interface{ LiveLine() *console.LiveLine })
	if !ok || onCI() {
		return nil
	}

	return lines.LiveLine()
}

func onCI() bool {
	ci, _ := util.GetEnv("CI")

	return php.ToBool(ci)
}

func (p *raisePhase) tick() {
	ticker := time.NewTicker(raisePhaseTick)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopping:
			return
		case <-ticker.C:
			p.mu.Lock()
			p.activity.Frame++
			p.mu.Unlock()
			p.draw()
		}
	}
}

func (p *raisePhase) draw() {
	p.mu.Lock()
	a := p.activity
	p.mu.Unlock()
	a.Elapsed = time.Since(p.started)
	p.live.Draw(a.Line(p.live.Width()))
}

// show names the step in hand on the live line; without one, a step to
// log gets its own line.
func (p *raisePhase) show(step string, log bool) {
	if p.live == nil {
		if log {
			p.io.WriteError(ui.MarkItem.Item()+step, true, io.Normal)
		}

		return
	}
	p.mu.Lock()
	p.activity.Step = step
	p.mu.Unlock()
	p.draw()
}

// advance counts a step done.
func (p *raisePhase) advance() {
	if p.live == nil {
		return
	}
	p.mu.Lock()
	p.activity.Done++
	p.mu.Unlock()
	p.draw()
}

// stop takes the live line off the terminal, if it is still there.
func (p *raisePhase) stop() {
	if p.live == nil {
		return
	}
	p.stopOnce.Do(func() {
		close(p.stopping)
		p.ticking.Wait()
		p.live.Clear()
	})
}

// end replaces the live line with the phase's outcome, marked as status;
// without one the title and the steps logged have said it.
func (p *raisePhase) end(status ui.CheckStatus, outcome string) {
	if p.live == nil {
		return
	}
	p.stop()
	p.io.WriteError(marked(p.io, status, outcome), true, io.Normal)
}
