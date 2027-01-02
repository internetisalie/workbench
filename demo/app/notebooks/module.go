// Package notebooks is the component that keeps notes in the database of the application.
package notebooks

import (
	"github.com/internetisalie/workbench/demo/database"
	store "github.com/internetisalie/workbench/demo/notes/notebooks"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/log"
)

// Module has the notebooks of one database, which it is given access to. It offers them and
// nothing else.
var Module = inject.NewModule(log.PackageLoggerName(1),
	inject.Provide[*store.API](func(access *database.Access) (*store.API, error) { return store.New(access) }),
	inject.Offers[*store.API](),
)
