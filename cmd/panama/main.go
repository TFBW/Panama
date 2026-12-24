// Command panama moves bulk files between systems, and keeps a record of every
// flow. See docs/SPEC.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/core"
)

const usage = `Usage:

  panama serve   --data DIR [--listen ADDRESS] [--trust NETWORK,...]
  panama example --data DIR

"serve" runs the server.
"example" creates a few accounts and a channel to try it with. It is temporary,
until there are proper commands for managing a server.

Use "panama COMMAND --help" for all the options of a command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	commands := map[string]func(context.Context, []string) error{"serve": serve, "example": example}
	var command func(context.Context, []string) error
	if len(os.Args) > 1 {
		command = commands[os.Args[1]]
	}
	if command == nil {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := command(ctx, os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "panama:", err)
		os.Exit(1)
	}
}

// parse reads a command's options. All of them need to know where the data is.
func parse(f *flag.FlagSet, args []string) (data string, err error) {
	f.StringVar(&data, "data", "", "`directory` for all of the server's data (required)")
	_ = f.Parse(args) // it exits on failure
	if data == "" {
		return "", errors.New("--data is required")
	}
	if f.NArg() > 0 {
		return "", fmt.Errorf("%q was not expected", f.Arg(0))
	}
	return data, nil
}

// openCatalogue opens the database, in a directory that only we can enter.
func openCatalogue(ctx context.Context, data string) (*sqlite.Catalogue, error) {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Stat(data)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("other users can get into %s; make it private with: chmod 700 %s", data, data)
	}
	return sqlite.Open(ctx, filepath.Join(data, "panama.db"))
}

// openStorage opens everything the server needs. The files are locked, so
// only one server can have them.
func openStorage(ctx context.Context, data string, settings core.Settings) (*core.Storage, func() error, error) {
	cat, err := openCatalogue(ctx, data)
	if err != nil {
		return nil, nil, err
	}
	files, err := fsstore.Open(filepath.Join(data, "files"))
	if err != nil {
		return nil, nil, errors.Join(err, cat.Close())
	}
	s := &core.Storage{Content: files, Catalogue: cat, Settings: settings, Now: time.Now}
	return s, func() error { return errors.Join(files.Close(), cat.Close()) }, nil
}
