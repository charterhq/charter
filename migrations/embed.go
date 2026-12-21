// Package migrations embeds the SQL schema of the Charter core and lists its Go migrations.
package migrations

import (
	"embed"

	"github.com/pressly/goose/v3"
)

//go:embed *.sql
var FS embed.FS

// Go are the migrations written in Go: their number is in the file name and in goose.NewGoMigration.
var Go = []*goose.Migration{backfill, indexes, outcomesIndex, toolEvents, connectionLive, searchIndexesMigration, runsOrg, orgEverywhere, objectKeyConnection}
