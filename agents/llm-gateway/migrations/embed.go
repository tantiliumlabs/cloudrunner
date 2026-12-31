// Package migrations holds the gateway's schema, embedded in the binary.
package migrations

import "embed"

// FS is the migration files.
//
//go:embed *.sql
var FS embed.FS
