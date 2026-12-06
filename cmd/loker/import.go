package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"loker/internal/importer"
	"loker/internal/store"
)

// runImport handles `lokerctl import --from <dir> [--dry-run]`; args follow "import".
func runImport(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	from := flags.String("from", "", "loker_state folder (read only)")
	dryRun := flags.Bool("dry-run", false, "report only, write nothing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *from == "" || flags.NArg() != 0 {
		return errors.New(usage)
	}
	file, err := dbPath()
	if err != nil {
		return err
	}
	if *dryRun {
		// A dry run must not create the database.
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			tmp, err := os.MkdirTemp("", "loker-dry-run-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			file = filepath.Join(tmp, "loker.db")
		}
	}
	db, err := store.Open(file)
	if err != nil {
		return err
	}
	defer db.Close()
	rep, err := importer.Import(ctx, db, *from, importer.Options{DryRun: *dryRun})
	if err != nil {
		return err
	}
	for _, s := range rep.Skipped {
		fmt.Println("skipped:", s)
	}
	for _, table := range slices.Sorted(maps.Keys(rep.Rows)) {
		fmt.Printf("%-14s %d rows\n", table, rep.Rows[table])
	}
	fmt.Printf("%-14s %d\n", "skipped", len(rep.Skipped))
	if *dryRun {
		fmt.Println("dry run: nothing written")
	}
	return nil
}
