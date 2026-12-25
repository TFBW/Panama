package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/client"
	"github.com/TFBW/Panama/internal/model"
)

// restored is a file that says that a server was made from a dump, and has yet to
// find out which files came with it.
const restored = "restored"

// create makes a new file for something private, and removes it again if write
// fails.
func create(path string, write func(io.Writer) error) (err error) {
	if path == "" {
		return errors.New("--output is required")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	return errors.Join(write(f), f.Sync(), f.Close())
}

// dumpAll copies the database and the settings of a server, which may be running.
func dumpAll(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("dump", flag.ExitOnError)
	data := dataFlag(f)
	output := f.String("output", "", "new `file` for the dump, readable only by you")
	if _, err := parse(f, args, 0); err != nil {
		return err
	}
	cat, err := openCatalogue(ctx, *data)
	if err != nil {
		return err
	}
	defer func() { _ = cat.Close() }()
	return create(*output, func(w io.Writer) error {
		// The copy goes next to the dump, because that is where there is room.
		dir, err := os.MkdirTemp(filepath.Dir(*output), ".panama-dump-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		if err := cat.Dump(ctx, filepath.Join(dir, database)); err != nil {
			return err
		}
		z := gzip.NewWriter(w)
		t := tar.NewWriter(z)
		if err := addToTar(t, database, filepath.Join(dir, database)); err != nil {
			return err
		}
		// The settings are optional.
		if err := addToTar(t, settings, filepath.Join(*data, settings)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return errors.Join(t.Close(), z.Close())
	})
}

func addToTar(t *tar.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: time.Now()}); err != nil {
		return err
	}
	_, err = io.CopyN(t, f, info.Size())
	return err
}

// restoreAll makes a new server from a dump.
func restoreAll(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("restore", flag.ExitOnError)
	data := dataFlag(f)
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	if *data == "" {
		return errors.New("--data is required")
	}
	in, err := os.Open(others[0])
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	if err := checkPrivate(*data); err != nil {
		return err
	}
	for _, name := range []string{database, settings, files, restored} {
		if exists(filepath.Join(*data, name)) {
			return fmt.Errorf("there is a server in %s already; restore into a new directory", *data)
		}
	}
	// If this fails, leave nothing behind that looks like a server.
	const partial = ".new"
	defer func() {
		if err != nil {
			for _, name := range []string{database, settings} {
				_ = os.Remove(filepath.Join(*data, name+partial))
			}
		}
	}()
	z, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("%s is not a dump: %w", others[0], err)
	}
	t := tar.NewReader(z)
	var found []string
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("%s is damaged, or not a dump: %w", others[0], err)
		}
		if h.Name != database && h.Name != settings || slices.Contains(found, h.Name) {
			return fmt.Errorf("%s is not a dump: there is %q in it", others[0], h.Name)
		}
		found = append(found, h.Name)
		if err := create(filepath.Join(*data, h.Name+partial), func(w io.Writer) error { _, err := io.Copy(w, t); return err }); err != nil {
			return err
		}
	}
	if !slices.Contains(found, database) {
		return fmt.Errorf("%s is not a dump: there is no database in it", others[0])
	}
	cat, err := sqlite.Open(ctx, filepath.Join(*data, database+partial))
	if err != nil {
		return err
	}
	if err := errors.Join(cat.Verify(ctx), cat.Close()); err != nil {
		return err
	}
	// From here on it is a server, if one that must first look for its files.
	if err := os.WriteFile(filepath.Join(*data, restored), nil, 0o600); err != nil {
		return err
	}
	slices.Sort(found)
	for _, name := range slices.Backward(found) { // the database last, as it is what makes this a server
		if err := os.Rename(filepath.Join(*data, name+partial), filepath.Join(*data, name)); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, `Restored a server into %[1]s, without any of the files that people sent.
If you have those, put them in %[2]s before you start it.
Look at %[3]s too: the addresses and the paths of certificates may be different here.
`, *data, filepath.Join(*data, files), filepath.Join(*data, settings))
	return nil
}

func channelArgument(text string) (model.ChannelRef, error) {
	r, err := model.ParseChannelRef(text)
	if err != nil {
		return r, fmt.Errorf("%q is not in the form GROUP/CHANNEL", text)
	}
	return r, nil
}

func exportChannel(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("export", flag.ExitOnError)
	connect := remote(f)
	output := f.String("output", "", "new `file` for the dump, readable only by you")
	messages := f.String("messages", "owed", "`which` messages to include: all; owed, for those that somebody is waiting for; or none")
	credentials := f.Bool("credentials", false, "include what the server needs to recognise the secrets and certificates of its accounts")
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	ch, err := channelArgument(others[0])
	if err != nil {
		return err
	}
	c, err := connect()
	if err != nil {
		return err
	}
	q := url.Values{"messages": {*messages}, "credentials": {fmt.Sprint(*credentials)}}
	return create(*output, func(w io.Writer) error {
		resp, err := c.Send(ctx, "GET", "/v1/"+ch.String()+"/dump?"+q.Encode(), nil, nil, 0)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		_, err = io.Copy(w, resp.Body)
		return err
	})
}

func importChannel(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("import", flag.ExitOnError)
	connect := remote(f)
	name := f.String("name", "", "call it `GROUP/CHANNEL` here (default: what it was called there)")
	dry := f.Bool("dry-run", false, "say what would be done, and do nothing")
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	if *name != "" {
		if _, err := channelArgument(*name); err != nil {
			return err
		}
	}
	c, err := connect()
	if err != nil {
		return err
	}
	in, err := os.Open(others[0])
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	q := url.Values{"as": {*name}, "dry_run": {fmt.Sprint(*dry)}}
	resp, err := c.Send(ctx, "POST", "/v1/-/channels/restore?"+q.Encode(), http.Header{"Content-Type": {"application/json"}}, in, info.Size())
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var r struct {
		Channel  string   `json:"channel"`
		Groups   []string `json:"groups_created"`
		Accounts []string `json:"accounts_created"`
		Existing []string `json:"accounts_existing"`
		Messages int      `json:"messages"`
		Owed     int      `json:"messages_owed"`
		Missing  int      `json:"files_missing"`
		Bytes    int64    `json:"bytes_missing"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return err
	}
	did := "created"
	if *dry {
		did = "would have created"
	}
	fmt.Printf("%s channel %s, with %d messages\n", did, r.Channel, r.Messages)
	for _, g := range r.Groups {
		fmt.Printf("%s group %s\n", did, g)
	}
	for _, a := range r.Accounts {
		fmt.Printf("%s account %s\n", did, a)
	}
	for _, a := range r.Existing {
		fmt.Printf("account %s is here already; make sure that it is the same one\n", a)
	}
	fmt.Printf("%d messages are owed, and %d files (%d bytes) are not here\n", r.Owed, r.Missing, r.Bytes)
	return nil
}

// fill copies whatever is owed on one server and missing there from another.
func fill(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("fill", flag.ExitOnError)
	connect := remote(f)
	from := f.String("from", "", "`URL` of the management port of the server that has the files")
	fromAs := f.String("from-as", os.Getenv("PANAMA_CURL"), "curl configuration `file` that says who you are there")
	fromName := f.String("from-name", "", "what the channel is called there, as `GROUP/CHANNEL` (default: the same)")
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	here, err := channelArgument(others[0])
	if err != nil {
		return err
	}
	there := here
	if *fromName != "" {
		if there, err = channelArgument(*fromName); err != nil {
			return err
		}
	}
	if *from == "" || *fromAs == "" {
		return errors.New("say where to copy from, and who you are there, with --from URL and --from-as FILE")
	}
	c, err := connect()
	if err != nil {
		return err
	}
	source, err := client.New(*from, *fromAs)
	if err != nil {
		return err
	}
	list, err := c.List(ctx, "/v1/"+here.String()+"/messages")
	if err != nil {
		return err
	}
	slices.Reverse(list) // oldest first, as they are the most urgent
	done := map[string]bool{}
	copied, bytes, failed := 0, int64(0), 0
	for _, m := range list {
		id, _ := m["message"].(string)
		fp, _ := m["fingerprint"].(string)
		if m["content_missing"] != true || done[fp] {
			continue
		}
		n, err := copyContent(ctx, source, c, "/v1/"+there.String()+"/messages/"+id+"/content", "/v1/"+here.String()+"/messages/"+id+"/content")
		if ctx.Err() != nil {
			return ctx.Err()
		} else if err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "panama: %v (message %s): %v\n", m["name"], id, err)
			continue
		}
		done[fp] = true
		copied++
		bytes += n
	}
	fmt.Printf("%d files copied (%d bytes), %d failed\n", copied, bytes, failed)
	if failed > 0 {
		return errors.New("some files are still missing; to try those again, run the same command")
	}
	return nil
}

func copyContent(ctx context.Context, from, to *client.Client, source, target string) (int64, error) {
	in, err := from.Send(ctx, "GET", source, http.Header{"Accept-Encoding": {"identity"}}, nil, 0)
	if err != nil {
		return 0, fmt.Errorf("reading it: %w", err)
	}
	defer func() { _ = in.Body.Close() }()
	out, err := to.Send(ctx, "PUT", target, http.Header{"Content-Type": {"application/octet-stream"}, "Expect": {"100-continue"}}, in.Body, in.ContentLength)
	if err != nil {
		return 0, fmt.Errorf("writing it: %w", err)
	}
	return in.ContentLength, out.Body.Close()
}
