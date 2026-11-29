// Package migrations embeds the Relay Coordinator registry schema.
package migrations

import "embed"

// Files contains the ordered Goose migrations.
//
//go:embed *.sql
var Files embed.FS
