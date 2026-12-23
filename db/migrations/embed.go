// Package migrations embeds the schema migrations, so that
// `forgecloud-server migrate` needs no files on disk. The schema is described
// in docs/03-database/schema-design.md.
package migrations

import "embed"

// FS holds the goose SQL migrations.
//
//go:embed *.sql
var FS embed.FS
