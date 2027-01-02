package logs

import (
	"testing"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/widgets/basic"
)

// A view that is gone before the window gets to its source does not open it.
func TestAViewThatIsGoneDoesNotOpenItsSource(t *testing.T) {
	for _, gone := range []bool{false, true} {
		w := workbench.New(t.Context(), basic.Text{Content: "home"})
		var load *workbench.Load
		if err := w.Load(workbench.Extension{Name: "Logs", Start: func(l *workbench.Load) error { load = l; return nil }}); err != nil {
			t.Fatal(err)
		}
		opened := 0
		log := New(load, func(*Lines) func() { opened++; return nil })
		opening := log.appear(func() {})
		if gone {
			log.disappear(opening)
		}
		gowakutest.New(t, w.Window(), gowakutest.Options{}).Settle()
		want := 1
		if gone {
			want = 0
		}
		if opened != want {
			t.Fatalf("gone %v: opened %d times, want %d", gone, opened, want)
		}
	}
}
