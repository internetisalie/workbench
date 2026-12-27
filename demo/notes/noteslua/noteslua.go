// Package noteslua is the demo's Lua extension: links.lua, and what it may ask about the
// notes. The script has no other way to them, and cannot change any.
package noteslua

import (
	"context"
	_ "embed"
	"sync"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/luaext"
)

// Script is the source of the extension.
//
//go:embed links.lua
var Script string

// Name is that of the extension.
const Name = "Mentions"

// Instance is one of the services with notes.
type Instance struct {
	Name  string // also that of its extension
	Notes notes.Notes
}

// New returns the extension. An instance that cannot be read is tried again every retry;
// until then its notes are not known, and no link leads to them.
func New(source string, retry time.Duration, instances ...Instance) workbench.Extension {
	x := &index{lists: make([][]notes.Note, len(instances)), instances: instances}
	return luaext.New(luaext.Options{
		Name: Name, Source: source, Side: workbench.Right,
		Modules: map[string]luaext.Module{"notes": {"all": x.all, "having": x.having}},
		Watch: func(ctx context.Context, changed func()) {
			var following sync.WaitGroup
			for i, instance := range instances {
				following.Go(func() {
					notes.Follow(ctx, instance.Notes, retry, func(now notes.Following) {
						x.set(i, now)
						changed()
					})
				})
			}
			following.Wait()
		},
	})
}

// index has the notes of all instances that can be reached.
type index struct {
	instances []Instance

	mu    sync.Mutex
	lists [][]notes.Note // by instance
}

func (x *index) set(i int, now notes.Following) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.lists[i] = nil
	if now.Err == nil {
		x.lists[i] = now.List.Notes
	}
}

func (x *index) all(string) []luaext.Row {
	return x.rows(func(notes.Note) bool { return true })
}

func (x *index) having(id string) []luaext.Row {
	return x.rows(func(n notes.Note) bool { return n.ID == id })
}

func (x *index) rows(wanted func(notes.Note) bool) []luaext.Row {
	x.mu.Lock()
	defer x.mu.Unlock()
	var rows []luaext.Row
	for i, instance := range x.instances {
		for _, note := range x.lists[i] {
			if wanted(note) {
				rows = append(rows, luaext.Row{"instance": instance.Name, "id": note.ID, "text": note.Text})
			}
		}
	}
	return rows
}
