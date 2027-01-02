package notesui

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/internetisalie/workbench"
)

// adds holds, by text, the new notes that were asked for and are not known to be saved, with
// how the latest request for each stands.
type adds map[string]workbench.Outcome

func (a adds) hear(text string, outcome workbench.Outcome) {
	if outcome == workbench.Accepted {
		delete(a, text)
		return
	}
	a[text] = outcome
}

func (a adds) unanswered() bool {
	return slices.Contains(slices.Collect(maps.Values(a)), workbench.Waiting)
}

// discard ends what the user typed, with the loading. Its error has each text that the user
// asked to keep and that is not known to be saved.
func (x *extension) discard() error {
	var lost []string
	for _, id := range slices.Sorted(maps.Keys(x.saves.edits)) {
		if !x.saves.isSaved(id) {
			lost = append(lost, fmt.Sprintf("%s: %q", id, x.saves.edits[id].text))
		}
	}
	for _, text := range slices.Sorted(maps.Keys(x.adding)) {
		lost = append(lost, fmt.Sprintf("a new note: %q", text))
	}
	if len(lost) == 0 {
		return nil
	}
	return errors.New("not known to be saved:\n" + strings.Join(lost, "\n"))
}
