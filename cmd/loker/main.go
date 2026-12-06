// Command loker is the Loker superapp binary.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

const usage = "usage: lokerctl serve | lokerctl import --from <dir> [--dry-run] | lokerctl admin token create <actor> | lokerctl admin backup <dir> | lokerctl mirror diff --dir <dir> | lokerctl sessions|jobs|watch|app|doc|notify|action ..."

var errNotImplemented = errors.New("not implemented")

func main() {
	commands := map[string]func(context.Context, []string) error{
		"serve":  runServe,
		"import": runImport,
		"admin":  runAdmin,
		"mirror": runMirror,
	}
	for _, area := range clientAreas {
		commands[area] = func(ctx context.Context, args []string) error { return runClient(ctx, area, args, os.Stdout) }
	}
	var run func(context.Context, []string) error
	if len(os.Args) > 1 {
		run = commands[os.Args[1]]
	}
	if run == nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[2:]); err != nil {
		slog.Error(os.Args[1], "err", err)
		os.Exit(1)
	}
}

// dbPath is LOKER_DB, default ~/.local/share/loker/loker.db.
func dbPath() (string, error) {
	return envOrHome("LOKER_DB", ".local/share/loker/loker.db")
}

// stateDir is LOKER_STATE_DIR, default the Hermes loker profile state (read only unless
// LOKER_MIRROR=on).
func stateDir() (string, error) {
	return envOrHome("LOKER_STATE_DIR", ".hermes/profiles/loker/loker_state")
}

func envOrHome(key, rel string) (string, error) {
	if v := os.Getenv(key); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, rel), nil
}
