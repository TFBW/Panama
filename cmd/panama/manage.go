package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/TFBW/Panama/internal/apply"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/client"
	"github.com/TFBW/Panama/internal/config"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// local is who gets the credit for what is done directly on the server.
const local = "(server console)"

func outputFlag(f *flag.FlagSet) *string {
	return f.String("output", "", "new `file` for the secret, readable only by you (default: show it)")
}

// openOutput creates the file for a secret. It comes first, so that no secret
// is made and then lost for want of somewhere to put it.
func openOutput(path string) (*os.File, error) {
	if path == "" {
		return os.Stdout, nil
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func writeSecret(f *os.File, account model.AccountRef, secret string) error {
	_, err := f.WriteString(client.CurlConfig(account.String(), secret))
	if f != os.Stdout {
		err = errors.Join(err, f.Close())
	}
	return err
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// initialise sets up a new server.
func initialise(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("init", flag.ExitOnError)
	data, output := dataFlag(f), outputFlag(f)
	name := f.String("admin", "", "the first administrator, as `group/account`; both are created")
	if _, err := parse(f, args, 0); err != nil {
		return err
	}
	if *data == "" {
		return errors.New("--data is required")
	}
	admin, err := model.ParseAccountRef(*name)
	if err != nil {
		return errors.New("--admin is required, in the form group/account, such as it/alice")
	}
	db := filepath.Join(*data, database)
	if exists(db) {
		return fmt.Errorf("there is already a server in %s", *data)
	}
	// A new database knows of none of the content, so the server would delete
	// it all as rubbish.
	if old := filepath.Join(*data, files); exists(old) {
		return fmt.Errorf("%s has files from an earlier server, which a new one would delete; restore its %s, or move the files away", old, database)
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	if err := checkPrivate(*data); err != nil {
		return err
	}
	out, err := openOutput(*output)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil && *output != "" {
			err = errors.Join(err, os.Remove(*output)) // it holds nothing of use
		}
	}()
	conf := filepath.Join(*data, settings)
	if c, err := os.OpenFile(conf, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_, err = c.WriteString(config.Example)
		if err := errors.Join(err, c.Close()); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	// Until it is ready the database has another name, so that failing partway
	// leaves nothing that looks like a server.
	const partial = ".new"
	for _, leftover := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(db + partial + leftover); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	cat, err := sqlite.Open(ctx, db+partial)
	if err != nil {
		return err
	}
	secret, err := firstAdministrator(ctx, cat, admin)
	if err := errors.Join(err, cat.Close()); err != nil {
		return err
	}
	if err := os.Rename(db+partial, db); err != nil {
		return err
	}
	if err := writeSecret(out, admin, secret); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Created a server in %s, with the administrator %s.\nIts settings are in %s. Start it with: panama serve --data %s\nTo sign in with a browser, get a password with: panama password --data %s %s\n", *data, admin, conf, *data, *data, admin)
	return nil
}

func firstAdministrator(ctx context.Context, cat catalogue.Catalogue, admin model.AccountRef) (string, error) {
	by := catalogue.Created{At: time.Now(), By: local}
	if err := cat.CreateGroup(ctx, catalogue.Group{Name: admin.Group, Created: by}); err != nil {
		return "", err
	}
	if err := cat.CreateAccount(ctx, catalogue.Account{AccountRef: admin, Kind: catalogue.Person, Created: by}); err != nil {
		return "", err
	}
	if err := cat.MakeAdministrator(ctx, admin, by); err != nil {
		return "", err
	}
	_, secret, err := (&core.Storage{Catalogue: cat, Now: time.Now}).NewSecret(ctx, admin, "from panama init", local)
	return secret, err
}

// remote adds the options that say which server to manage, and as whom.
func remote(f *flag.FlagSet) (connect func() (*client.Client, error)) {
	url := f.String("server", "http://127.0.0.1:8481", "`URL` of the server's management port")
	as := f.String("as", os.Getenv("PANAMA_CURL"), "curl configuration `file` that says who you are")
	return func() (*client.Client, error) {
		if *as == "" {
			return nil, errors.New("say who you are, with --as FILE")
		}
		return client.New(*url, *as)
	}
}

// secret gives an account a new secret, through a server or directly.
func secret(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("secret", flag.ExitOnError)
	data, output, connect := dataFlag(f), outputFlag(f), remote(f)
	title := f.String("title", "from panama secret", "what it is for, so that you know which to revoke")
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	account, err := model.ParseAccountRef(others[0])
	if err != nil {
		return err
	}

	var create func() (string, error)
	if *data != "" {
		cat, err := openCatalogue(ctx, *data)
		if err != nil {
			return err
		}
		defer func() { _ = cat.Close() }()
		create = func() (string, error) {
			_, secret, err := (&core.Storage{Catalogue: cat, Now: time.Now}).NewSecret(ctx, account, *title, local)
			return secret, err
		}
	} else {
		c, err := connect()
		if err != nil {
			return err
		}
		create = func() (string, error) {
			var reply struct {
				Secret string `json:"secret"`
			}
			_, err := c.Do(ctx, "POST", "/v1/"+account.Group+"/-/accounts/"+account.Account+"/credentials", "",
				map[string]string{"type": "secret", "title": *title}, &reply)
			return reply.Secret, err
		}
	}
	out, err := openOutput(*output)
	if err != nil {
		return err
	}
	secret, err := create()
	if err != nil {
		if out != os.Stdout { // and so is a new, empty file
			_ = out.Close()
			_ = os.Remove(*output)
		}
		return err
	}
	return writeSecret(out, account, secret)
}

func applyFile(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("apply", flag.ExitOnError)
	connect := remote(f)
	dry := f.Bool("dry-run", false, "say what would be done, and do nothing")
	all := f.Bool("unlisted", false, "name everything that the server has and the file does not")
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	c, err := connect()
	if err != nil {
		return err
	}
	file, err := os.Open(others[0])
	if err != nil {
		return err
	}
	defer file.Close()
	r, err := apply.Apply(ctx, c, file, *dry, os.Stdout)
	if err != nil {
		return fmt.Errorf("%s: %w", others[0], err)
	}
	note := ""
	if *dry {
		note = " (nothing was done, and the server has not checked the details)"
	}
	unnamed := 0
	for _, u := range r.Unlisted {
		switch {
		case u.StillRegistered:
			fmt.Printf("not in the file, but still registered: %s\n", u.What)
		case *all:
			fmt.Printf("not in the file: %s\n", u.What)
		default:
			unnamed++
		}
	}
	fmt.Printf("%d created, %d changed, %d unchanged, %d not in the file%s\n", r.Created, r.Changed, r.Unchanged, len(r.Unlisted), note)
	if unnamed > 0 {
		fmt.Println("What is not in the file is left alone. To see what that is, add --unlisted.")
	}
	return nil
}

// password gives a person a temporary password, through a server or directly.
func password(ctx context.Context, args []string) (err error) {
	f := flag.NewFlagSet("password", flag.ExitOnError)
	data, output, connect := dataFlag(f), outputFlag(f), remote(f)
	others, err := parse(f, args, 1)
	if err != nil {
		return err
	}
	account, err := model.ParseAccountRef(others[0])
	if err != nil {
		return err
	}
	var reply struct {
		Password string    `json:"password"`
		Expires  time.Time `json:"expires"`
	}
	write := func(w io.Writer) error {
		if *data != "" {
			cat, err := openCatalogue(ctx, *data)
			if err != nil {
				return err
			}
			defer func() { _ = cat.Close() }()
			reply.Password, reply.Expires, err = (&core.Storage{Catalogue: cat, Now: time.Now, Settings: core.DefaultSettings}).ResetPassword(ctx, account, local)
			if err != nil {
				return err
			}
		} else {
			c, err := connect()
			if err != nil {
				return err
			}
			if _, err := c.Do(ctx, "POST", "/v1/"+account.Group+"/-/accounts/"+account.Account+"/password", "", nil, &reply); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintln(w, reply.Password)
		return err
	}
	if *output == "" {
		err = write(os.Stdout)
	} else {
		err = create(*output, write)
	}
	if err == nil {
		fmt.Fprintf(os.Stderr, "This is a temporary password for %s. Whoever uses it must choose another at once. It expires on %s.\n", account, reply.Expires.Local().Format("2 January 2006 at 15:04"))
	}
	return err
}
