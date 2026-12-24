package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/core"
)

const (
	idleTimeout = 2 * time.Minute  // for a transfer making no progress
	grace       = 20 * time.Second // for transfers to finish when stopping
	tidyEvery   = time.Hour
)

func serve(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := f.String("listen", "127.0.0.1:8480", "`address` and port to listen on")
	trust := f.String("trust", "", "`networks`, such as 10.0.0.0/8, separated by commas, from which secrets are accepted over plain HTTP; this machine always is")
	maxFile := f.Int64("max-file", 0, "largest file to accept, in `bytes`; 0 for no limit")
	minFree := f.Float64("min-free", 100*core.DefaultSettings.MinFree, "`percentage` of the disk to leave free")
	data, err := parse(f, args)
	if err != nil {
		return err
	}
	networks, err := parseNetworks(*trust)
	if err != nil {
		return err
	}
	if *maxFile < 0 || *minFree < 0 || *minFree > 100 {
		return errors.New("--max-file cannot be negative, and --min-free must be from 0 to 100")
	}
	settings := core.DefaultSettings
	settings.MaxFile, settings.MinFree = *maxFile, *minFree/100
	storage, closeStorage, err := openStorage(ctx, data, settings)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeStorage()) }()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	server := &http.Server{
		Handler: (&api.Server{
			Storage: storage, Log: log, Trusted: networks, IdleTimeout: idleTimeout, Stopping: ctx.Done(),
		}).Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	log.Info("listening", "address", "http://"+l.Addr().String(), "data", data)
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(l) }()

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
	if err := server.Shutdown(late); err != nil {
		// Cutting transfers off is safe: they can all be resumed.
		log.Warn("some transfers were cut off")
		return server.Close()
	}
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

func parseNetworks(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		p, err := netip.ParsePrefix(n)
		if err != nil {
			return nil, fmt.Errorf("%q is not a network, such as 10.0.0.0/8", n)
		}
		if p != p.Masked() {
			return nil, fmt.Errorf("%s has bits set beyond its length; did you mean %s?", p, p.Masked())
		}
		out = append(out, p)
	}
	return out, nil
}
