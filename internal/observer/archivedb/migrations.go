package archivedb

import "embed"

// Migrations creates and upgrades the observer's SQLite archive.
//
//go:embed migrations/*.sql
var Migrations embed.FS
