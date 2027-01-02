package logs

import (
	"bytes"
	"regexp"
	"strings"
	"unicode/utf8"
)

const keptLines = 1024

// store keeps the newest lines of one opening and puts them together from chunks.
type store struct {
	lines []*line // oldest first
	// open has the unfinished line of each stream. A nil line stands for one that is no
	// longer kept and whose end has not arrived.
	open    map[string]*line
	written int            // lines ever started, which numbers them
	filter  *regexp.Regexp // nil matches every line
	columns columns
}

// columns is what the rows of an opening have had, so that they do not move when lines go.
type columns struct {
	time   bool
	stream int // characters of the longest stream name
}

// extend adds to the unfinished line of stream, or starts one.
func (s *store) extend(stream string, piece []byte, ended bool) {
	if s.open == nil {
		s.open = map[string]*line{}
	}
	ln, known := s.open[stream]
	if ln == nil {
		// Only the end of a line that is no longer kept: it makes no line.
		if known && len(bytes.TrimSuffix(piece, []byte("\r"))) == 0 {
			if ended {
				delete(s.open, stream)
			}
			return
		}
		ln = s.start(stream)
	}
	ln.extend(piece, ended)
	ln.look(s.filter)
	s.columns.time = s.columns.time || ln.stamp != ""
	s.columns.stream = max(s.columns.stream, utf8.RuneCountInString(ln.stream))
	if ended {
		delete(s.open, stream)
		return
	}
	s.open[stream] = ln
}

// start adds an empty line, and drops the oldest if there is no room.
func (s *store) start(stream string) *line {
	s.written++
	ln := &line{number: s.written, stream: strings.Clone(stream)}
	s.lines = append(s.lines, ln)
	if len(s.lines) > keptLines {
		oldest := s.lines[0]
		s.lines[0] = nil
		s.lines = s.lines[1:]
		if s.open[oldest.stream] == oldest {
			s.open[oldest.stream] = nil
		}
	}
	return ln
}

// clear drops the lines. The source goes on, and so do the columns.
func (s *store) clear() {
	s.lines = nil
	for stream := range s.open {
		s.open[stream] = nil
	}
}

// search makes query, taken literally and without regard to case, the filter.
func (s *store) search(query string) {
	s.filter = nil
	if query != "" {
		// Repeated, so that matches that touch are found as one.
		s.filter = regexp.MustCompile("(?i)(?:" + regexp.QuoteMeta(query) + ")+")
	}
	for _, ln := range s.lines {
		ln.look(s.filter)
	}
}

// matching returns the lines the filter lets through, oldest first.
func (s *store) matching() []*line {
	matching := make([]*line, 0, len(s.lines))
	for _, ln := range s.lines {
		if ln.match {
			matching = append(matching, ln)
		}
	}
	return matching
}
