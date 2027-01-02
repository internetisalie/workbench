// Package logs shows what a live source writes, in a panel of a workbench.
package logs

import (
	"bytes"
	"unicode/utf8"
)

const streamName = 16

// boundary is the longest length up to limit that ends after a whole character of s.
func boundary(s string, limit int) int {
	if len(s) <= limit {
		return len(s)
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return limit
}

// Lines is what one opening of a viewer shows. It belongs to the window's goroutine: a
// source that runs elsewhere uses it inside workbench.Load.Update, which queues without
// a bound, so the source waits until its last Update has run before it reads on. That wait
// also ends with the loading's context and with the stop of the opening, because an Update
// of an unloaded extension never runs.
type Lines struct {
	kept    store
	ready   bool
	failed  bool
	reason  string
	changed func() // tells the viewer that shows these lines, while there is one
}

// Write adds what a stream of the source wrote, and says that the source is open, as Ready
// does. A chunk may end anywhere. A line ends at "\n", and a "\r" before that is not part of
// it. A stream is told by the first 16 bytes of its name, which may be empty. An RFC 3339
// time and a space at the start of a line are shown as the time of the line. data is copied.
func (l *Lines) Write(stream string, data []byte) {
	stream = stream[:boundary(stream, streamName)]
	for len(data) > 0 {
		piece, rest, ended := bytes.Cut(data, []byte("\n"))
		data = rest
		l.kept.extend(stream, piece, ended)
	}
	l.ready = true
	l.tell()
}

// Ready says that the source is open. A source calls it as soon as that is so: until then
// the viewer says that it is loading, also if the source ends without a line.
func (l *Lines) Ready() {
	l.ready = true
	l.tell()
}

// Fail says why the source cannot be read. The lines that are there stay.
func (l *Lines) Fail(reason string) {
	l.ready, l.failed, l.reason = true, true, reason
	l.tell()
}

func (l *Lines) tell() {
	if l.changed != nil {
		l.changed()
	}
}
