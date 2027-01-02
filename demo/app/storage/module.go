// Package storage is the component that has the database of an application.
package storage

import (
	"github.com/internetisalie/workbench/demo/database"

	"code.internetisalie.net/glimmer/config"
	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/log"
)

// Module opens the database named by the setting storage.path, and closes it after all that
// uses it. It offers access, which cannot close it. The owner stays within the module's
// container.
var Module = inject.NewModule(log.PackageLoggerName(1),
	config.Bound[database.Config]("storage"),
	inject.Provide[*database.Owner](database.New),
	inject.Provide[*database.Access](database.Borrow),
	inject.Offers[*database.Access](),
)
