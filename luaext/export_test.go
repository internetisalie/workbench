package luaext

import (
	"github.com/internetisalie/workbench"

	lua "github.com/internetisalie/golua/runtime"
)

// Limits are those of every call into a script.
var Limits = &limits

// Spied is New, with spy among what each loading's runtime releases when it is closed.
func Spied(options Options, spy lua.UserDataResourceReleaser) workbench.Extension {
	return workbench.Extension{Name: options.Name, Start: func(l *workbench.Load) error {
		s, err := load(l, options)
		s.lua.NewUserDataValue(spy, nil)
		return err
	}}
}
