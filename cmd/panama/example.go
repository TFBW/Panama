package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// example sets up two units of an organisation. One produces logs, and the
// other collects them.
func example(ctx context.Context, args []string) (err error) {
	data, err := parse(flag.NewFlagSet("example", flag.ExitOnError), args)
	if err != nil {
		return err
	}
	cat, err := openCatalogue(ctx, data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cat.Close()) }()
	s := &core.Storage{Catalogue: cat, Now: time.Now}

	by := catalogue.Created{At: time.Now(), By: "panama"}
	site := model.AccountRef{Group: "isp-ops", Account: "site1"}
	loader := model.AccountRef{Group: "billing", Account: "loader"}
	logs := model.ChannelRef{Group: "isp-ops", Channel: "frobnicator-logs"}
	about := func(purpose, team string) catalogue.About {
		return catalogue.About{Purpose: purpose, Team: team, Contact: "Nobody: this is an example"}
	}
	for _, create := range []func() error{
		func() error {
			return cat.CreateGroup(ctx, catalogue.Group{Name: site.Group, Title: "ISP Operations", Created: by})
		},
		func() error {
			return cat.CreateGroup(ctx, catalogue.Group{Name: loader.Group, Title: "Billing", Created: by})
		},
		func() error {
			return cat.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: site, Created: by})
		},
		func() error {
			return cat.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: loader, Created: by})
		},
		func() error {
			return cat.CreateChannel(ctx, catalogue.Channel{ChannelRef: logs, Created: by,
				About: about("Daily logs from the frobnicators, for whoever needs them", "ISP Operations")})
		},
		func() error {
			return cat.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: logs, Publisher: "sites"}, Created: by,
				About: about("Each site sends its own log, nightly", "ISP Operations"), Accounts: []model.AccountRef{site}})
		},
		func() error {
			return cat.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: logs, Subscription: "billing"}, Created: by,
				About: about("Usage figures for invoices", "Billing"), Accounts: []model.AccountRef{loader}})
		},
	} {
		if err := create(); errors.Is(err, model.ErrExists) {
			return fmt.Errorf("%w; run this only once, on a new directory", err)
		} else if err != nil {
			return err
		}
	}

	dir := filepath.Join(data, "example")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, a := range []model.AccountRef{site, loader} {
		secret, err := s.NewSecret(ctx, a, "example", by.By)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, a.Account+".curlrc"), fmt.Appendf(nil, "user = \"%s:%s\"\n", a, secret), 0o600); err != nil {
			return err
		}
	}
	fmt.Printf(`Created an example in %[1]s. Start the server with:

  panama serve --data %[1]s

Then, in another window:

  export PANAMA_URL=http://127.0.0.1:8480

  # as the account that sends
  export PANAMA_CURL=%[2]s/site1.curlrc
  client/panama.sh send SOMEFILE isp-ops/frobnicator-logs

  # as the account that collects
  export PANAMA_CURL=%[2]s/loader.curlrc
  client/panama.sh list isp-ops/frobnicator-logs/billing
`, data, dir)
	return nil
}
