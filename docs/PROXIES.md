# Behind a proxy

Panama does not need a proxy. If there is one between it and its clients, three things
can go wrong: Panama may believe the wrong machine, large uploads may fail or
start again from nothing, and reasons for refusals may get lost.

`test/proxies.sh` takes the settings below from this file, and tests them.

## Being believed through a proxy

An account's record can list `10.1.2.3 via 10.0.0.1`: what the proxy at 10.0.0.1 passes
on for 10.1.2.3. For that, the proxy has to add the address of its client to the
end of `X-Forwarded-For`. Panama looks at nothing else.

| Proxy | Adds it |
|---|---|
| Apache (`ProxyPass`), Squid | By default |
| nginx, HAProxy | **Only if told to.** Otherwise, clients can write whatever they like there |

Panama cannot tell a proxy that does not add it from one that does. So **check each proxy
before you list it.** From a client, through the proxy:

    curl -H 'X-Forwarded-For: 192.0.2.99' http://PROXY/v1/-/util/source

The reply must have the client's real address in it, as in `10.1.2.3 via 10.0.0.1`. If it
says `192.0.2.99`, do not list that proxy: anybody who can reach it could pass for
anybody that is listed with it.

- Panama sees the address that the proxy connects from, which is not always the one
  that it listens on. The same command shows it.
- With two proxies in a row, Panama is told only of the last one, and what that one says is the
  address of the first.
- A proxy that says nothing at all looks like an ordinary client. If the address
  of its machine is listed by itself, everybody who uses the proxy is believed.

## Settings

### nginx

By default, nginx refuses files of more than 1 MB. It also takes in a whole file before it
passes any of it on, so a broken upload has to start again.

```nginx
server {
    listen 10.0.0.1:8480;
    client_max_body_size 0;
    location / {
        proxy_pass http://10.0.0.2:8480;
        proxy_http_version 1.1;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_read_timeout 5m;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

### Apache

Its defaults work: `ProxyPass / http://10.0.0.2:8480/`.

### HAProxy

```haproxy
frontend panama
    mode http
    bind 10.0.0.1:8480
    option forwardfor
    timeout client 5m
    default_backend panama

backend panama
    mode http
    timeout connect 5s
    timeout server 5m
    server panama 10.0.0.2:8480
```

## Other things to know

- **A proxy on Panama's own machine makes every client look local.** Panama then accepts
  secrets from all of them over plain HTTP, as it does from the machine itself. Such a
  proxy must do its own checking: accept only HTTPS, or only networks that you trust.
- **After 30 wrong passwords from one address, all sign-ins from there wait.** Everybody
  behind a proxy has the same address.
- **Client certificates do not get through** a proxy that handles HTTPS itself.
- **If a proxy handles HTTPS for the management port, do not offer that port over plain HTTP too.**
  Panama sees only plain HTTP, so it cannot mark the browser's session as being for HTTPS only.
- If a proxy refuses or breaks off an upload, the reason that a client sees may be the
  proxy's own, such as `502`. `panama.sh` and the browser ask Panama for permission
  before they send anything, so that its reasons arrive.
