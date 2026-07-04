// Package migrations embeds the SQL migration files so tests apply the
// exact production schema without depending on the goose CLI or cwd.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
