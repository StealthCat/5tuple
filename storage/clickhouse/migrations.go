// Package clickhouse holds the schema of the optional detailed history.
package clickhouse

import "embed"

// Migrations are applied in file name order. Every statement can be repeated.
//
//go:embed migrations/*.sql
var Migrations embed.FS
