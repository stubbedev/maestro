package console

import (
	"bytes"
	"testing"

	"github.com/stubbedev/maestro/internal/php"
)

func TestLiveLine_AroundWritesAboveTheLine(t *testing.T) {
	var buf bytes.Buffer
	out := NewStreamOutput(&buf, VerbosityNormal, nil, nil)
	l := &LiveLine{out: out}

	l.Around(func() { out.Write("before", true, OutputNormal) })
	l.Draw("waiting")
	l.Around(func() { out.Write("message", true, OutputNormal) })
	l.Clear()
	l.Around(func() { out.Write("after", true, OutputNormal) })

	eq(t, buf.String(), "before"+php.EOL+"\rwaiting\x1b[K"+"\r\x1b[K"+"message"+php.EOL+"\rwaiting\x1b[K"+"\r\x1b[K"+"after"+php.EOL)
}

func TestNewLiveLine_IsNilOffATerminal(t *testing.T) {
	decorated := true
	if l := NewLiveLine(NewStreamOutput(&bytes.Buffer{}, VerbosityNormal, &decorated, nil)); l != nil {
		t.Errorf("NewLiveLine = %v, want nil on a buffer", l)
	}
}
