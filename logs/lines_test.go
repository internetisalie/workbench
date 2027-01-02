package logs

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// chunk is what a source writes at once.
type chunk struct{ stream, data string }

// kept is what is kept of a line.
type kept struct{ stream, stamp, text string }

func contents(lines *Lines) []kept {
	all := []kept{}
	for _, ln := range lines.kept.lines {
		all = append(all, kept{stream: ln.stream, stamp: ln.stamp, text: ln.shown()})
	}
	return all
}

func TestLinesArePutTogether(t *testing.T) {
	long := strings.Repeat("a", 951) + strings.Repeat("é", 1024) + "z" // 3,000 bytes
	tests := []struct {
		name   string
		chunks []chunk
		want   []kept
	}{
		{
			name: "streams in turns, cut in a time, a character and a line end",
			chunks: []chunk{
				{stream: "stdout", data: "2027-01-02T15:0"},
				{stream: "stderr", data: "2027-01-02T15:04:06Z war"},
				{stream: "stdout", data: "4:05.5Z caf\xc3"},
				{stream: "stderr", data: "ning\r"},
				{stream: "stdout", data: "\xa9\r"},
				{stream: "stderr", data: "\nsecond"},
				{stream: "stdout", data: "\n"},
			},
			want: []kept{
				{stream: "stdout", stamp: "15:04:05.500", text: "café"},
				{stream: "stderr", stamp: "15:04:06.000", text: "warning"},
				{stream: "stderr", text: "second"},
			},
		},
		{
			name: "times",
			chunks: []chunk{{data: "2027-01-02T15:04:05Z utc\n" +
				"2027-01-02T15:04:05.25+02:00 east\n" +
				"2027-01-02T15:04:05.123456789Z nine digits\n" +
				"no time here\n" +
				"2027-13-02T15:04:05Z no such month\n" +
				"2027-01-02T15:04:05Z\n"}},
			want: []kept{
				{stamp: "15:04:05.000", text: "utc"},
				{stamp: "13:04:05.250", text: "east"},
				{stamp: "15:04:05.123", text: "nine digits"},
				{text: "no time here"},
				{text: "2027-13-02T15:04:05Z no such month"},
				{text: "2027-01-02T15:04:05Z"},
			},
		},
		{
			name:   "only the first time of a line is its time",
			chunks: []chunk{{data: "2027-01-02T15:04:05Z "}, {data: "2027-01-02T16:00:00Z x\n"}},
			want:   []kept{{stamp: "15:04:05.000", text: "2027-01-02T16:00:00Z x"}},
		},
		{
			name:   "a long line keeps its last bytes from a whole character on",
			chunks: []chunk{{data: long + "\n"}},
			want:   []kept{{text: strings.Repeat("é", 1023) + "z"}},
		},
		{
			name:   "the end of a long line that has not arrived is not counted",
			chunks: []chunk{{data: strings.Repeat("b", 3000) + "\r"}, {data: "\n"}},
			want:   []kept{{text: strings.Repeat("b", 2048)}},
		},
		{
			name:   "a time is not looked for in what is left of a long line",
			chunks: []chunk{{data: strings.Repeat("c", 10) + "2027-01-02T15:04:05Z " + strings.Repeat("d", 2027)}, {data: "\n"}},
			want:   []kept{{text: "2027-01-02T15:04:05Z " + strings.Repeat("d", 2027)}},
		},
		{
			name:   "what would break a row",
			chunks: []chunk{{data: "a\tb\rc\x1b[0m\u2028d\xff\n\n"}},
			want:   []kept{{text: "a    b c [0m d\uFFFD"}, {text: ""}},
		},
		{
			name:   "a stream is told by its first sixteen bytes",
			chunks: []chunk{{stream: "a-very-long-nameé of a stream", data: "x"}, {stream: "a-very-long-nameè", data: "y\n"}},
			want:   []kept{{stream: "a-very-long-name", text: "xy"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := &Lines{}
			for _, c := range tt.chunks {
				lines.Write(c.stream, []byte(c.data))
			}
			got := contents(lines)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("lines %q, want %q", got, tt.want)
			}
			for _, ln := range got {
				if !utf8.ValidString(ln.text) {
					t.Fatalf("%q is not UTF-8", ln.text)
				}
			}
		})
	}
}

// A source may write the next chunk into the same buffer.
func TestLinesKeepTheirOwnBytes(t *testing.T) {
	lines := &Lines{}
	buffer := []byte("first\nsec")
	lines.Write("stdout", buffer)
	copy(buffer, "XXXXXXXXX")
	want := []kept{{stream: "stdout", text: "first"}, {stream: "stdout", text: "sec"}}
	if got := contents(lines); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// A line holds no more of a large chunk than it keeps.
func TestALongLineHoldsOnlyWhatIsKept(t *testing.T) {
	held := func() int64 {
		var memory runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&memory)
		return int64(memory.HeapAlloc)
	}
	lines := &Lines{}
	chunk := []byte(strings.Repeat("a", 1<<20) + "\n")
	before := held()
	for range 32 {
		lines.Write("stdout", chunk)
	}
	if grown := held() - before; grown > 8<<20 {
		t.Fatalf("32 long lines hold %d bytes", grown)
	}
	runtime.KeepAlive(lines)
	runtime.KeepAlive(chunk)
}

// Bytes that are no text are copied as the replacement character.
func TestCopiedTextIsUTF8(t *testing.T) {
	lines := &Lines{}
	lines.Write("stdout", []byte("a\xff\xfeb\n"))
	if got, want := lines.kept.lines[0].copied(), "a\uFFFDb"; got != want {
		t.Fatalf("copied %q, want %q", got, want)
	}
}

func TestOnlyTheNewestLinesAreKept(t *testing.T) {
	lines := &Lines{}
	lines.Write("stderr", []byte("unfinished"))
	for i := 1; i <= 2000; i++ {
		lines.Write("stdout", fmt.Appendf(nil, "line %d\n", i))
	}
	var want []kept
	for i := 977; i <= 2000; i++ {
		want = append(want, kept{stream: "stdout", text: fmt.Sprintf("line %d", i)})
	}
	if got := contents(lines); !slices.Equal(got, want) {
		t.Fatalf("%d lines, from %q to %q", len(got), got[0].text, got[len(got)-1].text)
	}
	lines.Write("stderr", []byte(" goes on\n"))
	want = append(want[1:], kept{stream: "stderr", text: " goes on"})
	if got := contents(lines); !slices.Equal(got, want) {
		t.Fatalf("%d lines, the last %q", len(got), got[len(got)-1].text)
	}
}

// The end of a line that is no longer there is not a line of its own.
func TestTheEndOfADroppedLineMakesNoLine(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   []kept
	}{
		{name: "a line end", chunks: []string{"\n"}, want: []kept{}},
		{name: "a line end in two chunks", chunks: []string{"\r", "\n"}, want: []kept{}},
		{name: "the next line follows", chunks: []string{"\nnext\n"}, want: []kept{{stream: "stdout", text: "next"}}},
		{name: "text goes on as a new line", chunks: []string{"more", "\n"}, want: []kept{{stream: "stdout", text: "more"}}},
		{name: "a blank line afterwards stays", chunks: []string{"\n", "\n"}, want: []kept{{stream: "stdout", text: ""}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := &Lines{}
			lines.Write("stdout", []byte("unfinished"))
			lines.kept.clear()
			for _, c := range tt.chunks {
				lines.Write("stdout", []byte(c))
			}
			if got := contents(lines); !slices.Equal(got, tt.want) {
				t.Fatalf("lines %q, want %q", got, tt.want)
			}
		})
	}
}

// A line that grows is asked again whether the filter lets it through.
func TestTheFilterFollowsALine(t *testing.T) {
	lines := &Lines{}
	lines.Write("stdout", []byte("one\nne"))
	lines.kept.search("needle")
	matching := func() []string {
		all := []string{}
		for _, ln := range lines.kept.matching() {
			all = append(all, ln.shown())
		}
		return all
	}
	if got := matching(); len(got) != 0 {
		t.Fatalf("matching %q, want none", got)
	}
	lines.Write("stdout", []byte("edle\ntwo\n"))
	if got, want := matching(), []string{"needle"}; !slices.Equal(got, want) {
		t.Fatalf("matching %q, want %q", got, want)
	}
	lines.kept.search("")
	if got, want := matching(), []string{"one", "needle", "two"}; !slices.Equal(got, want) {
		t.Fatalf("matching %q, want %q", got, want)
	}
}

func TestMatchesThatTouchAreOneSpan(t *testing.T) {
	lines := &Lines{}
	lines.kept.search("A")
	spans := marked("aaaaxaa", lines.kept.filter)
	var got []string
	for _, s := range spans {
		got = append(got, fmt.Sprintf("%q %d", s.Text, s.Style.Weight))
	}
	want := []string{`"" 0`, `"aaaa" 600`, `"x" 0`, `"aa" 600`, `"" 0`}
	if !slices.Equal(got, want) {
		t.Fatalf("spans %q, want %q", got, want)
	}
}
