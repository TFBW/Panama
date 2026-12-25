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
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/config"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/metrics"
)

const (
	idleTimeout = 2 * time.Minute  // for a transfer making no progress
	grace       = 20 * time.Second // for transfers to finish when stopping
	tidyEvery   = time.Hour
	seenEvery   = 30 * time.Second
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
	files := &certs.Files{}
	for _, ca := range conf.ClientCAs {
		if err := files.AddAuthority(ca.Name, ca.Certificate, ca.RevocationList); err != nil {
			return err
		}
	}
	events := metrics.NewEvents()
	handlers := &api.Server{Storage: storage, Log: log, Trusted: conf.Trusted(), Authorities: files.Authorities(), Events: events, IdleTimeout: idleTimeout, Stopping: ctx.Done()}
	var servers []*http.Server
	var listeners []net.Listener
	for _, p := range []struct {
		what string
		config.Port
		port api.Port
	}{{"transfer", conf.Transfer, api.Transfer}, {"management", conf.Management.Port, api.Management}} {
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
				free, _, err := storage.Content.Space(ctx)
				return metrics.Server{FreeBytes: free, Certificates: files.ServerExpiry()}, err
			}),
			ReadHeaderTimeout: 30 * time.Second,
			WriteTimeout:      time.Minute,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		})
		listeners = append(listeners, l)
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
	done.Go(func() { tidy(chores, storage, events, log) })
	done.Go(func() { recordSeen(chores, storage, log) })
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

// tidy keeps removing what is no longer needed.
func tidy(ctx context.Context, s *core.Storage, events *metrics.Events, log *slog.Logger) {
	repeat(ctx, tidyEvery, func() {
		t, err := s.Tidy(ctx)
		// Even if it failed, some of it may have been done.
		unpublished := 0
		for a, n := range t.Unpublished {
			unpublished += n
			events.StagingExpired.Add(float64(n), a.Group, a.Account)
		}
		for sub, n := range t.Missed {
			log.Warn("files reached their age limit before they were collected", "subscription", sub.String(), "files", n)
		}
		if t.Unfinished+unpublished+t.Unneeded+t.Orphans > 0 {
			log.Info("tidied", "unfinished", t.Unfinished, "unpublished", unpublished, "unneeded", t.Unneeded, "orphans", t.Orphans)
		}
		if err != nil && ctx.Err() == nil {
			log.Error("tidying failed", "error", err)
		}
	})
}

// recordSeen keeps writing down who was seen.
func recordSeen(ctx context.Context, s *core.Storage, log *slog.Logger) {
	repeat(ctx, seenEvery, func() {
		if err := s.RecordSeen(ctx); err != nil && ctx.Err() == nil {
			log.Error("the latest activity was not recorded", "error", err)
		}
	})
}

// repeat does something now, and then at intervals until ctx ends.
func repeat(ctx context.Context, interval time.Duration, do func()) {
	every := time.NewTicker(interval)
	defer every.Stop()
	for {
		do()
		select {
		case <-every.C:
		case <-ctx.Done():
			return
		}
	}
}
