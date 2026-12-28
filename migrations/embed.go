// Package migrations embeds the SQL schema of the Charter core and lists its Go migrations.
package migrations

import (
	"embed"

	"github.com/pressly/goose/v3"
)

//go:embed *.sql
var FS embed.FS

// Go are the migrations written in Go: their number is in the file name and in goose.NewGoMigration.
var Go = []*goose.Migration{backfill, indexes, outcomesIndex, toolEvents, connectionLive, searchIndexesMigration, runsOrg, orgEverywhere, objectKeyConnection, changeStepsIndex}

// Oldest is the last migration a build has to know to work with the schema this build makes: the migrations after it
// only added. The migration that removes what earlier builds use raises it, here and in core_schema (CONTRIBUTING.md,
// Changes of the database).
const Oldest = 69

// StepValues is the last migration a core has to know to give a step a value of the answer of another.
const StepValues = 94

// Gather is the last migration a core has to know to read for a scenario before its model.
const Gather = 96

// ChangesMidway is the last migration a core has to know to let a model make changes while it works.
const ChangesMidway = 98

// Last is the number of the last migration this build knows.
func Last() int64 {
	files, _ := FS.ReadDir(".")
	var last int64
	for _, f := range files {
		n, _ := goose.NumericComponent(f.Name())
		last = max(last, n)
	}
	for _, m := range Go {
		last = max(last, m.Version)
	}
	return last
}
