package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"loker/internal/api"
	"loker/internal/store"
)

// runAdmin handles `lokerctl admin backup <dir>` and `lokerctl admin token create <actor>`;
// args follow "admin".
// It opens the database directly (bootstrap, docs 12a). Creating again replaces the actor's token.
func runAdmin(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "backup" {
		file, err := dbPath()
		if err != nil {
			return err
		}
		return backup(ctx, file, args[1], time.Now())
	}
	if len(args) != 3 || args[0] != "token" || args[1] != "create" {
		return errors.New(usage)
	}
	actor := args[2]
	if !slices.Contains([]string{"evan", "hermes", "cron"}, actor) {
		return fmt.Errorf("unknown actor %q: want evan, hermes or cron", actor)
	}
	config, err := os.UserConfigDir() // XDG_CONFIG_HOME, default ~/.config
	if err != nil {
		return err
	}
	dir := filepath.Join(config, "loker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := dbPath()
	if err != nil {
		return err
	}
	db, err := store.Open(file)
	if err != nil {
		return err
	}
	defer db.Close()

	// Write the file before storing the hash, so a failed write leaves the old token valid.
	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	token := rand.Text()
	_, err = fmt.Fprintln(tmp, token)
	if err := errors.Join(err, tmp.Chmod(0o600), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := store.New(db).UpsertActorToken(ctx, store.UpsertActorTokenParams{
		Name: actor, TokenHash: sql.NullString{String: api.HashToken(token), Valid: true},
	}); err != nil {
		return err
	}
	path := filepath.Join(dir, "token-"+actor)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}

const backupDays = 14

// backup writes dir/loker-<date>.db (mode 0600) from the database at file and removes
// backups older than backupDays. It neither creates nor migrates the database.
func backup(ctx context.Context, file, dir string, now time.Time) error {
	abs, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=rw&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String()) // driver registered by internal/store
	if err != nil {
		return err
	}
	defer db.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// VACUUM INTO accepts an empty file, so the copy is private from the start. The
	// rename keeps an earlier backup of the day until the new one is complete.
	tmp, err := os.CreateTemp(dir, ".loker-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	defer tmp.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp.Name()); err != nil {
		return fmt.Errorf("backup %s: %w", abs, err)
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	path := filepath.Join(dir, "loker-"+now.Format(time.DateOnly)+".db")
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	fmt.Println(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	oldest := now.AddDate(0, 0, 1-backupDays).Format(time.DateOnly)
	for _, e := range entries {
		date, prefixed := strings.CutPrefix(e.Name(), "loker-")
		date, suffixed := strings.CutSuffix(date, ".db")
		if _, err := time.Parse(time.DateOnly, date); err != nil || !prefixed || !suffixed || date >= oldest {
			continue // not one of ours, or recent enough
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
