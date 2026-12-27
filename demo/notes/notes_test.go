package notes_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
)

// forgetful has lost the changes that Follow asks for first.
type forgetful struct {
	notes.Notes
	lists int
}

func (f *forgetful) List(context.Context) (notes.List, error) {
	f.lists++
	return notes.List{At: notes.Position(f.lists), Notes: []notes.Note{{ID: "NOTE-1", Text: []string{"old", "new"}[f.lists-1]}}}, nil
}

func (f *forgetful) Changes(ctx context.Context, after notes.Position, _ time.Duration) ([]notes.Change, error) {
	if after == 1 {
		return nil, notes.ErrTooOld
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestFollowReadsANewListWhenItsPositionIsTooOld(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var shown []string
	notes.Follow(ctx, new(forgetful), time.Millisecond, func(now notes.Following) {
		if now.Err != nil {
			t.Errorf("the list is marked as old: %v", now.Err)
		}
		shown = append(shown, now.List.Notes[0].Text)
		if len(shown) == 2 {
			cancel()
		}
	})
	if !slices.Equal(shown, []string{"old", "new"}) {
		t.Fatalf("shown: %q", shown)
	}
}
