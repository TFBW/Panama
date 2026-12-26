# Publishing files

You need to be a **publisher** on a channel. Whoever manages the channel arranges that.

## In a browser

1. Open the channel, and drop files under "Publish something", or choose them. Each is sent
   at once, to a place that only you can see.
2. If the connection breaks, the upload carries on by itself when it is back.
3. **Press "Publish".** Until then, nobody else can see the files.

To put one file in several channels at once, use your staging area, under **Files.** It goes to all of
them, or if one refuses it, to none.

## From a script

**The page of each publisher has these commands with the right names in them.** As when
[collecting](collecting.md#from-a-script), first say where the server is and who you are, and get the
script:

```sh setup
export PANAMA_URL=http://panama.example:8480
export PANAMA_CURL=lab-maker.curlrc
curl -sS -K "$PANAMA_CURL" -O "$PANAMA_URL/files/panama.sh"
```

Then send a file:

```sh publish
sh panama.sh send report.csv lab/results:maker
```

If that is interrupted, run it again. It sends only what is missing. `maker` is the publisher, which
you can leave out if your account is only one of them on this channel.

### With curl alone

```sh publish-curl
file=report.csv
fp=sha256-$(sha256sum <"$file" | cut -d' ' -f1)-$(wc -c <"$file" | tr -d ' ')
curl -fsS -K "$PANAMA_CURL" -T "$file" "$PANAMA_URL/v1/~/staging/$fp?name=$(basename "$file")" &&
curl -fsS -K "$PANAMA_CURL" -X POST "$PANAMA_URL/v1/~/staging/$fp/publish?channel=lab/results:maker"
```

The address has the hash and the length of the file in it. That is how Panama knows that it arrived
whole, and that it has a file already, so that it need not be sent.

## Names

A name can have letters, digits and `. _ ~ -` in it, and begins with a letter, a digit or `_`. The
browser and `panama.sh` change other names to suit. A channel can have rules of its own, or change
names, such as to put the date in front. Then you are told what a file is called there.

Two files in a channel can have the same name, unless the channel says otherwise. They are still two
files.

## If you made a mistake

**A file can never be changed once it is published.** Withdraw it, on its page, and publish the right
one. Nobody can collect it after that, but whoever has it already still has it. The page shows
who that is, so tell them.

## If it is refused

| What you see | What to do |
|---|---|
| `410`, closed | The channel takes no more files. The message says where to go instead, if anybody wrote that down |
| `413`, too large | The file is over the limit of the channel or server, or your staging area is full |
| `422` | Either the file changed while it was being sent, or its name breaks the channel's rules. The message says which |
| `507`, not enough free space | Every file on the server is still promised to somebody. Tell whoever runs the server, and **keep the file** |

Whatever goes wrong, a file is never half published.
