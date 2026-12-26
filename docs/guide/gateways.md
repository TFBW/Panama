# Files for people without an account

Your customers, or everybody who has signed up on your web site, can have files from Panama without an
account in it. Your site already knows who they are. So let them all share one account, and put a
**gateway** between them and Panama that decides who may in.

Panama then knows who gives the files out, which is whom to ask before a channel is turned off. It does not know
the people. **If you ever need to know who had which file, keep the logs of the gateway.**

This is for reading only. Whoever has to publish, or to confirm what they collect, needs
[an account of their own](accounts.md). If a file is for anybody at all, a gateway without a sign-in works too.

## Setting it up

Make one account for the gateway, and a [courtesy subscription](collecting.md#only-looking) on each channel that its
people may read:

```yaml portal.yaml
groups:
  portal:
    accounts:
      customers:
        kind: system
        title: Everybody who signs in to our web site
        team: Web
        believed_from: [10.0.0.3]    # the gateway
  lab:
    channels:
      results:
        subscriptions:
          portal:
            purpose: Customers fetch these from our web site
            team: Web
            accounts: [portal/customers]
            courtesy: true
            backlog: true
```

```sh portal
panama apply --server http://panama.example:8481 --as admin.curlrc portal.yaml
```

**If two kinds of people may see different channels, make two accounts.** Panama cannot tell apart the people behind
one.

With `believed_from`, the gateway only has to say who it is, and Panama checks the address. **Prefer that to a
secret.** Everything else on the gateway's machine can say the same, so give that machine nothing else to do for people whom
you do not trust.

## Never pass a request on

A gateway should **make a request of its own,** with only what Panama needs in it. If it passes on the one that it got,
a visitor decides what else is in there. Panama refuses most of those, because it can see that they
came from a browser, but do not rely on that.

## With nginx

Here, 10.0.0.2 is Panama. For each request, nginx first asks your own site at 10.0.0.4 whether this person may have the
file. It sends the same cookies along, and any `2xx` means yes, while `401` or `403` means no.

```nginx
server {
    listen 10.0.0.3:80;    # with HTTPS, on a real one

    location ~ "^/results/(?<id>[0-9a-z]{26})/" {
        limit_except GET { deny all; }
        auth_request /may-in;
        try_files /nothing @panama;    # there is no such file, so it goes on to @panama
    }

    location @panama {
        # A new request, and nothing from the old one but which part of the file is wanted.
        proxy_pass http://10.0.0.2:8480/v1/lab/results/subscriptions/portal/messages/$id/content;
        proxy_pass_request_headers off;
        proxy_pass_request_body off;
        proxy_set_header Panama-Account portal/customers;
        proxy_set_header Range $http_range;
        proxy_set_header If-Range $http_if_range;

        # What goes wrong inside is nothing for strangers to read.
        proxy_intercept_errors on;
        error_page 400 401 403 409 500 503 =502 @broken;
        error_page 404 410 =404 @gone;
        proxy_hide_header Panama-Notice;

        proxy_http_version 1.1;
        proxy_buffering off;
        proxy_read_timeout 5m;
    }
    location @broken { return 502; }
    location @gone { return 404; }

    location = /may-in {
        internal;
        proxy_pass http://10.0.0.4:8000/may-in;
        proxy_pass_request_body off;
        proxy_set_header Content-Length "";
        proxy_set_header X-Original-URI $request_uri;
    }

    location / {
        proxy_pass http://10.0.0.4:8000;    # your own site
    }
}
```

Use an address and not a name in the `proxy_pass` to Panama. nginx looks up a name there each time, and needs a `resolver` for
that.

**The pages with the links are for your site to make.** It gets the list as the gateway does, so it needs an
address that Panama believes as well, or has to be on the same machine:

```sh portal-list
curl -fsS -H 'Panama-Account: portal/customers' -H 'Accept: application/json' \
  http://panama.example:8480/v1/lab/results/subscriptions/portal/messages
```

The link for each is `/results/`, then its `message`, and then its `name`. nginx looks only at the ID. The name is there
for people to read. For the newest version of a file, take the last one in the list with that name.

## With a program of your own

It can do the same in any language, if it gets these right:

- **Hand the file on as it arrives.** If it is held in memory first, a large one brings the program down.
- **Pass on `Range`** from the visitor, and from Panama the status, `Content-Length`, `Content-Range` and
  `Content-Disposition`. Without them, a broken download has to start again.
- **Stop when the visitor goes away,** or it goes on fetching for nobody.
- **Do not let a download keep a worker busy.** Somebody with a slow line can take hours over one file. Where
  each request has a process or thread of its own, as in much of PHP and Python, a few people are enough to stop the
  site. Then let nginx move the files, as above.

## If it does not work

| What you see | What it means |
|---|---|
| `401` or `403` | Your site said no. nginx passes that on |
| `404` | The file is not there any more, or the link is wrong |
| `502` | Something is wrong inside. Panama cannot be reached, does not believe the gateway, or does not have its account on that subscription |

Panama's log has the reason for each refusal, which the visitor does not get. If the gateway is not believed, [ask
Panama](accounts.md#other-ways-for-programs-to-say-who-they-are) from there where its requests come from.
