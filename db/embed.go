// Package db holds the embedded SQL migrations.
package db

import "embed"

// Migrations contains migrations/NNNN_name.sql files.
//
//go:embed migrations/*.sql
var Migrations embed.FS
