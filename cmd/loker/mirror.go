package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"loker/internal/mirror"
	"loker/internal/store"
)

// runMirror handles `lokerctl mirror diff --dir <dir>`; args follow "mirror".
func runMirror(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "diff" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("mirror diff", flag.ContinueOnError)
	dir := flags.String("dir", "", "folder holding applications.json and watchlist.json (read only)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || flags.NArg() != 0 {
		return errors.New(usage)
	}
	file, err := dbPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); err != nil {
		return err // a diff must not create the database
	}
	db, err := store.Open(file)
	if err != nil {
		return err
	}
	defer db.Close()
	diffs, err := mirror.Diff(ctx, db, *dir)
	if err != nil {
		return err
	}
	for _, d := range diffs {
		fmt.Println(d)
	}
	if len(diffs) > 0 {
		return fmt.Errorf("%d differences", len(diffs))
	}
	fmt.Println("no differences")
	return nil
}
