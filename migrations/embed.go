// Package migrations embeds the SQL files. They run in name order, each once,
// each in its own transaction.
package migrations

import "embed"

// Files holds all migrations.
//
//go:embed *.sql
var Files embed.FS
