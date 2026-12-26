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

On the server:

  panama init   --data DIR --admin GROUP/ACCOUNT [--output FILE]
  panama serve  --data DIR [--config FILE]
  panama secret --data DIR GROUP/ACCOUNT [--output FILE]
  panama password --data DIR GROUP/ACCOUNT [--output FILE]
  panama dump   --data DIR --output FILE
  panama restore --data DIR FILE

From anywhere that can reach the management port:

  panama apply  [--server URL] --as FILE [--dry-run] [--unlisted] CONTENTS.yaml
  panama secret [--server URL] --as FILE GROUP/ACCOUNT [--output FILE]
  panama password [--server URL] --as FILE GROUP/ACCOUNT [--output FILE]
  panama export [--server URL] --as FILE GROUP/CHANNEL --output FILE
  panama import [--server URL] --as FILE FILE [--dry-run]
  panama fill   [--server URL] --as FILE GROUP/CHANNEL --from URL --from-as FILE

Anywhere:

  panama version

"init" sets up a new server and its first administrator.
"serve" runs the server.
"apply" creates or changes groups, accounts, channels, publishers and
subscriptions, to match a file.
"secret" gives an account a new secret. The first form is for when nobody can
sign in.
"password" gives a person a temporary password, for signing in with a browser.
"dump" copies everything but the files that people send, while the server runs,
and "restore" makes a new server of that. "export" and "import" do the same for
one channel, and "fill" copies the files that somebody is still waiting for from
one server to another. docs/guide/moving.md explains how to use them.

--as names a curl configuration file, such as "init" and "secret" write. The
default is the file that PANAMA_CURL names.

Use "panama COMMAND --help" for all the options of a command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	commands := map[string]func(context.Context, []string) error{"init": initialise, "serve": serve, "apply": applyFile, "secret": secret, "password": password,
		"dump": dumpAll, "restore": restoreAll, "export": exportChannel, "import": importChannel, "fill": fill, "version": sayVersion, "--version": sayVersion}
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

// parse reads a command's options, and exactly n other arguments, which may
// come before or after them.
func parse(f *flag.FlagSet, args []string, n int) (others []string, err error) {
	for {
		_ = f.Parse(args) // it exits on failure
		if f.NArg() == 0 {
			break
		}
		others = append(others, f.Arg(0))
		args = f.Args()[1:]
	}
	if len(others) > n {
		return nil, fmt.Errorf("%q was not expected", others[n])
	} else if len(others) < n {
		return nil, fmt.Errorf("something is missing; see: panama %s --help", f.Name())
	}
	return others, nil
}

func dataFlag(f *flag.FlagSet) *string {
	return f.String("data", "", "`directory` for all of the server's data")
}

const (
	database = "panama.db"
	settings = "panama.yaml"
	files    = "files"
)

// openCatalogue opens the database that "panama init" made, in a directory that
// only we can enter.
func openCatalogue(ctx context.Context, data string) (*sqlite.Catalogue, error) {
	if data == "" {
		return nil, errors.New("--data is required")
	}
	if _, err := os.Stat(filepath.Join(data, database)); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no server in %s; create one with: panama init", data)
	}
	if err := checkPrivate(data); err != nil {
		return nil, err
	}
	return sqlite.Open(ctx, filepath.Join(data, database))
}

// checkPrivate makes sure that only we can enter a directory.
func checkPrivate(dir string) error {
	info, err := os.Stat(dir)
	if err == nil && info.Mode().Perm()&0o077 != 0 {
		err = fmt.Errorf("other users can get into %s; make it private with: chmod 700 %s", dir, dir)
	}
	return err
}

// openStorage opens everything the server needs. The files are locked, so
// only one server can have them.
func openStorage(ctx context.Context, data string, settings core.Settings) (*core.Storage, func() error, error) {
	cat, err := openCatalogue(ctx, data)
	if err != nil {
		return nil, nil, err
	}
	store, err := fsstore.Open(filepath.Join(data, files))
	if err != nil {
		return nil, nil, errors.Join(err, cat.Close())
	}
	s := &core.Storage{Content: store, Catalogue: cat, Settings: settings, Now: time.Now}
	return s, func() error { return errors.Join(store.Close(), cat.Close()) }, nil
}
