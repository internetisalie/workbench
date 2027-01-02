package logs

import (
	"bytes"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	lineBytes = 2048
	// clock is how the time of a line is shown, which is stampCells characters.
	clock      = "15:04:05.000"
	stampCells = len(clock)
)

// line is one line of a source, which may still be growing.
type line struct {
	number int // never used again by the same opening
	stream string
	stamp  string // the time as shown, if the line began with one
	text   []byte // as it came, in memory of its own
	cut    bool   // its start is gone
	match  bool   // the filter lets it through
	cells  int    // width of the shown text in columns of a monospace font, at most
}

// extend adds piece. ended says that the line is whole now.
func (ln *line) extend(piece []byte, ended bool) {
	ln.text = append(ln.text, piece...)
	if ln.stamp == "" && !ln.cut {
		ln.takeStamp()
	}
	if ended {
		ln.text = bytes.TrimSuffix(ln.text, []byte("\r"))
	}
	kept := tail(ln.text, ended)
	ln.cut = ln.cut || len(kept) < len(ln.text)
	ln.text = kept
}

// takeStamp moves a time at the start of the text into stamp.
func (ln *line) takeStamp() {
	first, rest, found := bytes.Cut(ln.text, []byte(" "))
	if !found {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, string(first))
	if err != nil {
		return // the line does not begin with a time
	}
	ln.stamp, ln.text = at.UTC().Format(clock), rest
}

// tail returns the last lineBytes of text, from the start of a character on, in memory of
// their own. A "\r" at the end of an unfinished line is not counted, as it may go.
func tail(text []byte, ended bool) []byte {
	keep := lineBytes
	if !ended && bytes.HasSuffix(text, []byte("\r")) {
		keep++
	}
	if len(text) <= keep {
		return text
	}
	from := len(text) - keep
	for skipped := 1; skipped < utf8.UTFMax && !utf8.RuneStart(text[from]); skipped++ {
		from++
	}
	return bytes.Clone(text[from:])
}

// copied is the text as Copy logs gives it.
func (ln *line) copied() string {
	return strings.ToValidUTF8(string(bytes.TrimSuffix(ln.text, []byte("\r"))), "\uFFFD")
}

// shown is the text as the viewer draws and searches it, on one line.
func (ln *line) shown() string {
	return strings.Map(printable, strings.ReplaceAll(ln.copied(), "\t", "    "))
}

// printable replaces what would break a row into several.
func printable(r rune) rune {
	if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
		return ' '
	}
	return r
}

// look takes note of what the viewer asks of the line's text.
func (ln *line) look(filter *regexp.Regexp) {
	shown := ln.shown()
	ln.match = filter == nil || filter.MatchString(shown)
	ln.cells = cells(shown)
}

// cells counts two columns for what is not ASCII, which is the most that takes.
func cells(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= utf8.RuneSelf {
			n++
		}
	}
	return n
}
