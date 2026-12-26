package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/config"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/library"
	"github.com/TFBW/Panama/internal/metrics"
	"github.com/TFBW/Panama/internal/model"
	"github.com/TFBW/Panama/internal/ui"
)

const (
	idleTimeout   = 2 * time.Minute  // for a transfer making no progress
	grace         = 20 * time.Second // for transfers to finish when stopping
	tidyEvery     = time.Hour
	seenEvery     = 30 * time.Second
	announceEvery = time.Minute
)

func serve(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("serve", flag.ExitOnError)
	data := dataFlag(f)
	file := f.String("config", "", "configuration `file` (default panama.yaml in the data directory, if there is one)")
	if _, err := parse(f, args, 0); err != nil {
		return err
	}
	var conf config.Config
	if *file != "" {
		conf, err = config.Load(*file)
	} else if conf, err = config.Load(filepath.Join(*data, settings)); errors.Is(err, os.ErrNotExist) {
		conf, err = config.Default(), nil
	}
	if err != nil {
		return err
	}
	storage, closeStorage, err := openStorage(ctx, *data, conf.Settings())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeStorage()) }()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("starting", "version", version())
	files := &certs.Files{}
	for _, ca := range conf.ClientCAs {
		if err := files.AddAuthority(ca.Name, ca.Certificate, ca.RevocationList); err != nil {
			return err
		}
	}
	events := metrics.NewEvents()
	storage.Reclaimed = func(r catalogue.Removed) {
		events.ReclaimedBytes.Add(float64(r.Bytes))
		log.Info("made room", "files", len(r.Files), "bytes", r.Bytes)
		logMissed(log, "files were removed to make room before they were collected", r.Missed)
	}
	storage.Damaged = func(k content.Key, fault error) {
		events.IntegrityFailures.Add(1)
		log.Error("a stored file is damaged; uploading it again will repair it", "key", string(k), "fault", fault)
	}
	shown, err := conf.Map()
	if err != nil {
		return err
	}
	var pages http.Handler
	switch dir := conf.Management.UI; dir {
	case "off":
	case "on":
		pages, err = ui.Handler("")
	default:
		pages, err = ui.Handler(dir)
	}
	if err != nil {
		return err
	}
	guide, err := library.Handler()
	if err != nil {
		return err
	}
	handlers := &api.Server{Library: guide, Address: conf.Transfer.Address, Version: version(), UI: pages, Configuration: shown, Storage: storage, Log: log, Trusted: conf.Trusted(), Authorities: files.Authorities(), Events: events, IdleTimeout: idleTimeout, Stopping: ctx.Done()}
	var servers []*http.Server
	var listeners []net.Listener
	for _, p := range []struct {
		what string
		config.Port
		port api.Port
	}{{"transfer", conf.Transfer.Port, api.Transfer}, {"management", conf.Management.Port, api.Management}} {
		server := &http.Server{
			Handler:           handlers.Handler(p.port, p.Certificates()),
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
			// With HTTP/2, curl does not wait for permission before it sends a
			// file, so refusing one would no longer cost next to nothing.
			Protocols: new(http.Protocols),
		}
		server.Protocols.SetHTTP1(true)
		scheme := "http"
		if p.Certificate != "" {
			certificate, err := files.AddServer(p.what, p.Certificate, p.Key)
			if err != nil {
				return err
			}
			server.TLSConfig = certs.TLS(certificate, p.Certificates() != api.NoCertificates)
			scheme = "https"
		}
		l, err := net.Listen("tcp", p.Listen)
		if err != nil {
			return err
		}
		defer l.Close() // in case the other cannot be opened
		if p.port == api.Transfer {
			handlers.Transfer, handlers.TransferHTTPS = l.Addr(), scheme == "https"
		}
		log.Info("listening", "for", p.what, "address", scheme+"://"+l.Addr().String())
		servers = append(servers, server)
		listeners = append(listeners, l)
	}
	if conf.Metrics.Listen != "" {
		l, err := net.Listen("tcp", conf.Metrics.Listen)
		if err != nil {
			return err
		}
		defer l.Close()
		log.Info("listening", "for", "metrics", "address", "http://"+l.Addr().String()+"/metrics")
		servers = append(servers, &http.Server{
			Handler: handlers.MetricsHandler(func(ctx context.Context) (metrics.Server, error) {
				free, total, err := storage.Content.Space(ctx)
				return metrics.Server{Version: version(), ClockJump: storage.Clock().Jump, FreeBytes: free, FloorBytes: storage.Floor(total), Certificates: files.ServerExpiry()}, err
			}),
			ReadHeaderTimeout: 30 * time.Second,
			WriteTimeout:      time.Minute,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		})
		listeners = append(listeners, l)
	}
	// Put everything in order before the first request is answered.
	// Accepting the clock can make a deadline pass at once.
	clockSettled := make(chan struct{}, 1)
	storage.ClockEvent = func(e catalogue.Event) {
		log.Warn(e.Type, "by", e.Actor, "details", e.Data.Text())
		select {
		case clockSettled <- struct{}{}:
		default:
		}
	}
	if err := storage.WatchClock(ctx); err != nil {
		return err
	}
	if marker := filepath.Join(*data, restored); exists(marker) {
		present, missing, err := storage.Reconcile(ctx)
		if err != nil {
			return err
		}
		log.Warn("this server was restored from a dump", "files", present, "missing", missing)
		if err := os.Remove(marker); err != nil {
			return err
		}
	}
	// Somebody may have put right what was damaged.
	if err := storage.Catalogue.RecheckDamaged(ctx); err != nil {
		return err
	}
	failed := make(chan error, len(servers))
	for i, server := range servers {
		go func() {
			if server.TLSConfig != nil {
				failed <- server.ServeTLS(listeners[i], "", "")
			} else {
				failed <- server.Serve(listeners[i])
			}
		}()
	}
	go files.Watch(ctx, log)
	if conf.Management.PlainHTTP {
		log.Warn("management is over plain HTTP, so anyone watching the network can steal an administrator's secret")
	}

	chores, stopChores := context.WithCancel(ctx)
	var done sync.WaitGroup
	done.Go(func() { tidy(chores, clockSettled, storage, events, log) })
	done.Go(func() { recordSeen(chores, storage, log) })
	done.Go(func() { announce(chores, storage, log) })
	if every := conf.IntegrityScan(); every > 0 {
		done.Go(func() { checkContent(chores, storage, every, log) })
	}
	defer func() { // before the storage is closed
		stopChores()
		done.Wait()
		if err := storage.RecordSeen(context.Background()); err != nil {
			log.Error("the latest activity was not recorded", "error", err)
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	log.Info("stopping")
	late, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var stopped sync.WaitGroup
	for _, server := range servers {
		stopped.Go(func() {
			if server.Shutdown(late) != nil {
				// Cutting transfers off is safe: they can all be resumed.
				log.Warn("some transfers were cut off")
				_ = server.Close()
			}
		})
	}
	stopped.Wait()
	return nil
}

// tidy keeps removing what is no longer needed, and what has reached its
// deadline.
func tidy(ctx context.Context, wake <-chan struct{}, s *core.Storage, events *metrics.Events, log *slog.Logger) {
	repeat(ctx, wake, func() time.Duration {
		t, err := s.Tidy(ctx)
		// Even if it failed, some of it may have been done.
		unpublished := 0
		for a, n := range t.Unpublished {
			unpublished += n
			events.StagingExpired.Add(float64(n), a.Group, a.Account)
		}
		logMissed(log, "files reached their deadline before they were collected", t.Missed)
		if t.Unfinished+unpublished+t.Shredded+t.Unneeded+t.Orphans+t.Pruned > 0 {
			log.Info("tidied", "unfinished", t.Unfinished, "unpublished", unpublished, "deadline", t.Shredded, "unneeded", t.Unneeded, "orphans", t.Orphans, "records", t.Pruned)
		}
		if err != nil && ctx.Err() == nil {
			log.Error("tidying failed", "error", err)
			return time.Minute
		}
		if t.Next.IsZero() {
			return tidyEvery
		}
		return min(tidyEvery, max(t.Next.Sub(s.TrustedNow()), time.Second))
	})
}

func logMissed(log *slog.Logger, what string, missed map[model.SubscriptionRef]int) {
	for sub, n := range missed {
		log.Warn(what, "subscription", sub.String(), "files", n)
	}
}

// recordSeen keeps writing down who was seen, and what the time is.
func recordSeen(ctx context.Context, s *core.Storage, log *slog.Logger) {
	repeat(ctx, nil, func() time.Duration {
		if err := s.RecordSeen(ctx); err != nil && ctx.Err() == nil {
			log.Error("the latest activity was not recorded", "error", err)
		}
		if err := s.WatchClock(ctx); err != nil && ctx.Err() == nil {
			log.Error("watching the clock failed", "error", err)
		}
		return seenEvery
	})
}

// announce keeps looking for whoever has become late or overdue, for the event
// feed.
func announce(ctx context.Context, s *core.Storage, log *slog.Logger) {
	repeat(ctx, nil, func() time.Duration {
		if _, err := s.Catalogue.Announce(ctx, s.Now()); err != nil && ctx.Err() == nil {
			log.Error("looking for what to announce failed", "error", err)
		}
		return announceEvery
	})
}

// checkContent keeps looking for stored files that have been damaged.
func checkContent(ctx context.Context, s *core.Storage, every time.Duration, log *slog.Logger) {
	repeat(ctx, nil, func() time.Duration {
		wait, err := s.CheckContent(ctx, every)
		if err != nil && ctx.Err() == nil {
			log.Error("checking stored files failed", "error", err)
			return time.Minute
		}
		return wait
	})
}

// repeat calls f until ctx is done, waiting between calls for as long as f says,
// or until something arrives on wake, which may be nil.
func repeat(ctx context.Context, wake <-chan struct{}, f func() time.Duration) {
	for {
		select {
		case <-time.After(f()):
		case <-wake:
		case <-ctx.Done():
			return
		}
	}
}
