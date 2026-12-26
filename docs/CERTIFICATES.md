# HTTPS and certificates

Panama works without any of this. On a trusted network, plain HTTP and secrets are enough. You need this if clients cross a network you do not trust, or if your organisation insists.

There are two separate things here:

- **The server's certificate** makes HTTPS possible. Clients check it to be sure that they have the right server.
- **Clients' certificates** are optional, and need HTTPS. They are an alternative to secrets, for proving who a client is.

Section 7.2 of the [specification](SPEC.md) has the exact rules.

## HTTPS

In `panama.yaml`, give a port a certificate and its key:

```yaml
transfer:
  listen: 0.0.0.0:8480
  certificate: /etc/panama/server.crt
  key: /etc/panama/server.key
```

- The files are in PEM form. If the certificate was issued by way of an intermediate one, put that in the same file, after it.
- Names of files that are not in full are relative to `panama.yaml`.
- The key must not be readable by everyone on the machine.
- **When you replace the files, the server notices within seconds.** There is no need to restart it. If the new files are of no use, it says so in its log and carries on with the old ones.
- The server's log warns daily from 30 days before a certificate expires.

If clients do not already trust the CA that issued the certificate, they need the CA's own certificate. For `curl`, that is one more line in the configuration file:

```
cacert = "/path/ca.crt"
```

## A private CA

If you have no CA, `examples/private-ca.sh` makes one with `openssl`:

```sh
examples/private-ca.sh init ca "Example Panama CA"
examples/private-ca.sh server ca panama.example 10.1.2.3
```

List every name and address that clients will use to reach the server. The results are `ca/server.crt` and `ca/server.key`, and clients will need `ca/ca.crt`.

**Keep the directory private, and off the server if you can.** Anyone with `ca/ca.key` can pretend to be the server, or any client.

Certificates last two years. To renew one, run the same command again.

## Certificates for clients

First, tell the server which CA to believe about clients:

```yaml
client_cas:
  - name: private
    certificate: /etc/panama/ca.crt
    revocation_list: /etc/panama/ca.crl     # optional
```

**List only CAs that issue certificates to your own clients.** Never list a public one: anybody can get a certificate from those.

Then make a certificate for the client:

```sh
examples/private-ca.sh client ca isp-ops/site1
```

A certificate says only who its owner is. Panama has to be told which account that means. Do that in a file for `panama apply`:

```yaml
groups:
  isp-ops:
    accounts:
      site1:
        kind: system
        certificates:
          - {title: Private CA, ca: private, subject: "CN=site1,O=isp-ops"}
```

That is all that 200 sites need: 200 such entries, and no secrets to hand out. Only administrators can register certificates.

The client's `curl` configuration file then says:

```
cert = "/path/isp-ops.site1.crt"
key = "/path/isp-ops.site1.key"
cacert = "/path/ca.crt"
```

### Finding the subject

The subject must match exactly, and its parts must be in the right order. There are two easy ways to get it:

- Try the certificate. The server's refusal quotes the subject, ready to copy.
- `openssl x509 -in site1.crt -noout -subject -nameopt RFC2253`

A renewed certificate with the same subject needs no change on the server. Instead of `subject`, you can give `dns_name`, which must be among the certificate's DNS names.

### Without a CA

Register the certificate itself, which may be self-signed:

```yaml
certificates:
  - title: Report loader
    certificate: |
      -----BEGIN CERTIFICATE-----
      ...
```

When it is renewed, register the new one too, unless it has the same key.

**Taking a certificate out of the file, or correcting it there, does not take away the old one.** `panama apply` never removes anything, but it does say "not in the file, but still registered". Delete that registration in the browser, or through the API.

### Taking access away

- **Quickest:** delete the registration, or disable the account. That works from the next request.
- **For one certificate among several with the same subject:** revoke it with the CA. `examples/private-ca.sh revoke ca FILE.crt` also updates `ca/ca.crl`. Copy that to the server, which notices within seconds.

If a CA has issued certificates by way of intermediate CAs, its own revocation list does not cover what those issued. List the intermediate CA in `client_cas` instead, with its own list.

### Accepting nothing but certificates

`client_certificates: required` on a port refuses secrets there. On the management port, certificates are off unless you ask for them, because browsers interrupt people to choose one.

## When it does not work

| What you see | What it means |
|---|---|
| `Client sent an HTTP request to an HTTPS server` | The address should begin with `https://` |
| `curl: (60) SSL certificate problem` | `curl` does not trust the server. Is `cacert` set, and is the name you used in the server's certificate? |
| `say who you are` | No certificate arrived. Are `cert` and `key` set? Is there a proxy in between? One that decrypts HTTPS hides the client's certificate |
| `is not registered to any account that can sign in` | The CA is known, but no account has this subject, or the account is disabled |
| `is not from a CA that this server accepts` | The CA is not in `client_cas`, or an intermediate certificate is missing from the client's file |
| `was not issued for use by clients` | It is a server's certificate |
| `expired on` | Renew it |
| `is not valid until` | It is too new for the server's clock, which `GET /v1/-/util/time` shows. One of the clocks is wrong |
