package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"loker/internal/api"
	"loker/internal/importer"
	"loker/internal/mirror"
	"loker/internal/service"
	"loker/internal/store"
	"loker/internal/worker"
	"loker/web"
)

const (
	defaultAddr  = "127.0.0.1:9140"
	scanInterval = time.Minute
)

func runServe(ctx context.Context, args []string) error {
	if len(args) != 0 {
		return errors.New(usage)
	}
	file, err := dbPath()
	if err != nil {
		return err
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	db, err := store.Open(file)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(ctx)
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		if err := importer.Run(ctx, db, dir, scanInterval); err != nil && ctx.Err() == nil {
			slog.Error("scanner stopped", "err", err)
		}
	}()
	defer func() { cancel(); <-scanned }() // before db.Close

	svc := service.New(db)
	// The mirror overwrites files Hermes reads, so it is opt-in (plan stage 2 [ACC]).
	mirrored := os.Getenv("LOKER_MIRROR") == "on"
	if mirrored {
		defer startMirror(db, svc, dir)() // flushes after the server stopped, before db.Close
	}
	if err := store.New(db).PurgeIdempotencyKeys(ctx, time.Now().Add(-24*time.Hour).UTC().Format(time.RFC3339)); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cmp.Or(os.Getenv("LOKER_ADDR"), defaultAddr))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return err
	}
	// Chat needs the Hermes key. The worker starts only once the port is ours, so a
	// second instance cannot recover the tasks of a running one.
	chat := os.Getenv("LOKER_HERMES_KEY") != ""
	if chat {
		cfg, err := worker.ConfigFromEnv()
		if err != nil {
			ln.Close()
			return err
		}
		w := worker.New(svc, db, cfg) // before the server: it sets the token limit
		working, stop := context.WithCancel(ctx)
		worked := make(chan struct{})
		go func() {
			defer close(worked)
			if err := w.Run(working); err != nil && working.Err() == nil {
				slog.Error("worker stopped", "err", err)
			}
		}()
		defer func() { stop(); <-worked }() // before the mirror flush and db.Close
	}
	srv := newServer(api.New(api.Config{DB: db, Service: svc, UI: web.FS, Port: port, StateDir: dir, Done: ctx.Done(), Chat: chat}))
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	slog.Info("listening", "addr", ln.Addr().String(), "db", file, "state_dir", dir, "mirror", mirrored, "chat", chat)
	select {
	case err := <-failed:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
	}
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// startMirror exports now and after every command touching applications or the
// watchlist, and rewrites pending_action.json after every command touching actions,
// with or without a worker. The returned func flushes pending exports and stops.
func startMirror(db *sql.DB, svc *service.Service, dir string) (stop func()) {
	trigger := make(chan struct{}, 1)
	notify := func() {
		select {
		case trigger <- struct{}{}:
		default: // an export is already pending
		}
	}
	acted := make(chan struct{}, 1)
	acted <- struct{}{} // a crash or manual edit may have left pending_action.json stale
	svc.OnCommit(func(c service.Change) {
		if c.Applications || c.Watchlist {
			notify()
		}
		if c.Actions {
			select {
			case acted <- struct{}{}:
			default: // an export is already pending
			}
		}
	})
	notify()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := mirror.Run(ctx, db, dir, trigger); err != nil && ctx.Err() == nil {
			slog.Error("mirror stopped", "err", err)
		}
	})
	pending := func() {
		if err := mirror.ExportPending(context.WithoutCancel(ctx), db, dir); err != nil {
			slog.Error("mirror pending action", "err", err)
		}
	}
	wg.Go(func() {
		for {
			select {
			case <-acted:
				pending()
			case <-ctx.Done():
				select {
				case <-acted:
					pending()
				default:
				}
				return
			}
		}
	})
	return func() { cancel(); wg.Wait() }
}

func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second, // event streams set their own per write

		IdleTimeout: 2 * time.Minute,
	}
}
