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
	"github.com/TFBW/Panama/internal/config"
	"github.com/TFBW/Panama/internal/core"
)

const (
	idleTimeout = 2 * time.Minute  // for a transfer making no progress
	grace       = 20 * time.Second // for transfers to finish when stopping
	tidyEvery   = time.Hour
)

func serve(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("serve", flag.ExitOnError)
	data := dataFlag(f)
	file := f.String("config", "", "configuration `file` (default panama.yaml in the data directory, if there is one)")
	if _, err := parse(f, args, 0); err != nil {
		return err
	}
	conf := config.Default()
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
	handlers := &api.Server{Storage: storage, Log: log, Trusted: conf.Trusted(), IdleTimeout: idleTimeout, Stopping: ctx.Done()}
	var servers []*http.Server
	failed := make(chan error, 2)
	for _, p := range []struct {
		what, listen string
		port         api.Port
	}{{"transfer", conf.Transfer.Listen, api.Transfer}, {"management", conf.Management.Listen, api.Management}} {
		l, err := net.Listen("tcp", p.listen)
		if err != nil {
			return err
		}
		defer l.Close() // in case the other cannot be opened
		log.Info("listening", "for", p.what, "address", "http://"+l.Addr().String())
		server := &http.Server{
			Handler:           handlers.Handler(p.port),
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		}
		servers = append(servers, server)
		go func() { failed <- server.Serve(l) }()
	}
	if conf.Management.PlainHTTP {
		log.Warn("management is over plain HTTP, so anyone watching the network can steal an administrator's secret")
	}

	tidied := make(chan struct{})
	tidyCtx, stopTidying := context.WithCancel(ctx)
	go func() { defer close(tidied); tidy(tidyCtx, storage, log) }()
	defer func() { stopTidying(); <-tidied }() // before the storage is closed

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
func tidy(ctx context.Context, s *core.Storage, log *slog.Logger) {
	every := time.NewTicker(tidyEvery)
	defer every.Stop()
	for {
		switch t, err := s.Tidy(ctx); {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Error("tidying failed", "error", err)
		case t != core.Tidied{}:
			log.Info("tidied", "unfinished", t.Unfinished, "unpublished", t.Unpublished, "unneeded", t.Unneeded, "orphans", t.Orphans)
		}
		select {
		case <-every.C:
		case <-ctx.Done():
			return
		}
	}
}
