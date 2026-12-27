package workbench

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// The toolkit shows Markdown but does not say what is prose in it, and has no way to add a
// link to what it shows. So another parser finds the prose here, and links are written
// into the source.
var parser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough)).Parser()

type run struct{ start, end int }

// proseIn returns the stretches of plain text in a Markdown source. It leaves out code,
// links, images, every paragraph with HTML in it, and all from a table with HTML in it on.
func proseIn(source string) []run {
	var runs []run
	_ = ast.Walk(parser.Parse(text.NewReader([]byte(source))), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan, *ast.Link, *ast.Image, *ast.AutoLink:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			at := run{n.Segment.Start, n.Segment.Stop}
			if last := len(runs) - 1; last >= 0 && runs[last].end == at.start {
				runs[last].end = at.end
			} else {
				runs = append(runs, at)
			}
		default:
			if n.Type() == ast.TypeBlock && hasHTML(n) {
				if n.Kind() == east.KindTable { // for the toolkit, the table ends there and HTML begins
					return ast.WalkStop, nil
				}
				return ast.WalkSkipChildren, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return runs
}

// hasHTML reports whether the text directly in block n, or anywhere in it if it is a table,
// has HTML.
func hasHTML(n ast.Node) bool {
	found := false
	_ = ast.Walk(n, func(c ast.Node, _ bool) (ast.WalkStatus, error) {
		if c != n && c.Type() == ast.TypeBlock && n.Kind() != east.KindTable {
			return ast.WalkSkipChildren, nil
		}
		if found = c.Kind() == ast.KindRawHTML; found {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

// canLink reports whether source[start:end] can become a link without a change in how
// anything else is shown.
func canLink(source string, start, end int) bool {
	match := source[start:end]
	if match == "" || strings.ContainsAny(match, "\\`*[]<>&|~!\r\n") || strings.Trim(match, "_ ") != match {
		return false
	}
	before, after := source[:start], source[end:]
	if strings.HasPrefix(after, "&") { // it may stand for a letter or a digit
		return false
	}
	if strings.HasSuffix(before, "!") || strings.HasSuffix(before, "\\") || strings.HasSuffix(before, "]") {
		return false
	}
	// Beside a bracket, a marker of emphasis may work differently than beside a letter. It
	// does not if it is a plain one, with a space on its other side or a mark after it.
	const markers = "*_~"
	outside := strings.TrimRight(before, markers)
	last, _ := utf8.DecodeLastRuneInString(outside)
	if marker := before[len(outside):]; marker != "" && (!plain(marker) || outside != "" && !unicode.IsSpace(last)) {
		return false
	}
	outside = strings.TrimLeft(after, markers)
	next, _ := utf8.DecodeRuneInString(outside)
	if marker := after[:len(after)-len(outside)]; marker != "" &&
		(!plain(marker) || outside != "" && !unicode.IsSpace(next) && !strings.ContainsRune(".,;:?", next)) {
		return false
	}
	return true
}

// plain reports whether marker is one or two of the same character.
func plain(marker string) bool { return len(marker) == 1 || len(marker) == 2 && marker[0] == marker[1] }

var words = regexp.MustCompile(`\S+`)

// addresses are the words that the toolkit may make a link of without any marks, in order.
type addresses []run

func addressesIn(source string) addresses {
	var all addresses
	for _, at := range words.FindAllStringIndex(source, -1) {
		word := source[at[0]:at[1]]
		if strings.Contains(word, "://") || strings.Contains(word, "www.") || strings.Contains(word, "@") {
			all = append(all, run{at[0], at[1]})
		}
	}
	return all
}

func (a addresses) contain(at int) bool {
	i, _ := slices.BinarySearchFunc(a, at, func(r run, at int) int { return cmp.Compare(r.end, at+1) })
	return i < len(a) && a[i].start <= at
}
