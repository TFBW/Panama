# Running a server

One program does it all. It needs a directory, and nothing else.

## Starting one

```sh start
panama init --data /srv/panama --admin lab/admin --output admin.curlrc
panama serve --data /srv/panama
```

The first makes the directory, a group, and an administrator, whose secret is in `admin.curlrc`. **That file can do
anything,** so look after it. The second runs the server.

To sign in with a browser, make yourself a password, and open port 8481:

```sh password
panama password --data /srv/panama lab/admin
```

It also works when nobody can sign in, because it uses the directory and not the server. So does `panama secret`.

## Ports

| Port | For | Who can reach it at first |
|---|---|---|
| 8480 | Sending and collecting files | Only this machine |
| 8481 | Everything, and these pages | Only this machine |
| 8482 | Metrics | Only this machine. It asks nobody who they are |

## Settings

They are in `panama.yaml` in the directory. The file explains each one, and **Server** at the top of these pages shows
what they are now. Restart the server after you change it.

The first that you need is to let others in:

```yaml
transfer:
  listen: 0.0.0.0:8480
trusted_networks: [10.0.0.0/8]
```

- **Secrets are refused over plain HTTP, except from `trusted_networks` and the machine itself.** Anybody who can
  watch such a network can copy them. If you cannot trust the network, use [HTTPS](certificates.md#https).
- For the port for management, you also need either HTTPS or `plain_http: true`. An SSH tunnel does without both:
  `ssh -L 8481:127.0.0.1:8481 server`.
- If clients know the server by another name than people with browsers do, set `address` under `transfer`. The
  commands that these pages show then have that name in them.

## The disk

Give Panama a disk or partition of its own. **It fills up, and that is not a fault:** files stay for as long as
there is room, and make way for new ones. `free_space_floor_percent` is how much it leaves free.

What matters is whether there is room for everything that is promised, which by default is 14 days of all that is
published. If there is not, new files are refused with `507`. The [metrics](metrics.md) say how close that is.

Files are in `files`, and everything else is in a database beside them. Do not touch either.

## Looking after it

- **Copies.** `panama dump` copies all the records while the server runs, but not the files. See [Moving and
  copying](moving.md#a-whole-server).
- **Alerts.** Let something watch the metrics, and at least whether the server is there at all. See [Collecting
  metrics](metrics.md).
- **Newer versions.** Stop the server, make a copy of its directory, and start the new program. It brings the database up to
  date by itself. **The old program cannot read it after that,** so you need the copy to go back.
- **Which version is this?** `panama version`, or **Server** at the top of these pages.

## If the clock jumps

If the clock leaps ahead, or the server was off for more than a day, files may seem to be past their time when they
are not. Panama then deletes nothing on that account, and says so on the first page. If the clock is wrong, put
it right. If it is right, say so under **Server.** If nobody does anything, Panama accepts it after 72 hours.

## If files are damaged

Panama reads every file again once in 30 days. If one is not what it was, the first page says so, and the file
is no longer handed out. The log says which it is. **Sending the same file again repairs it,** whoever does so.
Then suspect the disk.
