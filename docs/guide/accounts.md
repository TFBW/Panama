# Accounts and signing in

An **account** is a person or a system. Its name has two parts, such as `lab/eli`: the group that it
belongs to, and its own name. It can have a part in channels of any group.

## Signing in with a browser

Use the full name of your account and your password. If you have no password, or have forgotten it,
an administrator can give you a temporary one. It lasts 7 days, and you choose your own when you
first use it.

- A password has at least 12 characters. A few unrelated words are easier to remember than one odd one.
- You are signed out after 8 hours without doing anything, or 24 hours in all.
- After several wrong passwords, you have to wait for longer each time. Nobody is ever locked out.

**Your password is only for the browser.** Scripts use a secret.

## Secrets

A **secret** lets a program do what its account can do. To make one for yourself, open your account, at the
top right, and choose "Make a secret". An administrator can do that for any account, on its page.

It is shown only once. "Save as a file for curl" makes a file such as `lab-eli.curlrc`, which has this in it:

```text
user = "lab/eli:panama_..."
```

Keep the file where only that program can read it. `curl -K` and `panama.sh` read it, so that the secret is never
on a command line, where others could see it.

**Make a separate one for each program,** and say in its title which it is for. Then you can revoke one
without stopping the rest. A secret does not run out.

From the command line, an administrator does it like this:

```sh secrets
for name in maker eli worker; do
  panama secret --server http://panama.example:8481 --as admin.curlrc lab/$name --output lab-$name.curlrc
done
```

## Other ways for programs to say who they are

| | Suits | See |
|---|---|---|
| **A certificate** | Organisations that insist on them | [HTTPS and certificates](certificates.md#certificates-for-clients) |
| **No proof at all,** only an address on the network | Machines on a network that is itself the security, such as those of a render farm | Below |

An account's record can list where it is believed without proof, such as `10.1.2.17-10.1.2.56`. From there, a
program needs only a file that says who it is, which is no secret:

```text
header = "Panama-Account: lab/worker"
```

**Whatever has one of those addresses can pass for that account.** So this never works for people or
administrators, nor from a browser. If the program comes through a proxy, read [Behind a proxy](proxies.md) first.
[render-farm.yaml](../../examples/render-farm.yaml) sets up a whole farm in this way.

If you are not sure where Panama thinks that a request comes from, ask it from there:

```sh source
curl -sS http://panama.example:8480/v1/-/util/source
```

## Who can do what

| | Can |
|---|---|
| **Administrator** | Anything, on the whole server. Only administrators make accounts and secrets for others |
| **Channel manager** of a group | Look after its channels, and decide who publishes and subscribes. See its accounts and its history |
| **Publisher** on a channel | Publish to it, and withdraw what they published |
| **Subscriber** | Collect the files of that subscription, end it, and confirm that it is still needed |
| **Anybody with an account** | See every channel, who publishes and collects, and why. Add notes. Subscribe to channels that are open |

Nobody can do something without a record that says so. To find out why an account can do something, open it: all
that it has a part in is there.

## When somebody leaves

**Disable the account.** From the next moment it can do nothing, and its secrets stop working. Nothing is
deleted, and you can enable it again. Its page shows what it had a part in, and so what may stop.

If only one secret got out, revoke that one.

## If it does not work

| What you see | What it means |
|---|---|
| `401`, unknown account or wrong secret | The name is not in full, the secret was revoked, or the account is disabled. Panama does not say which |
| `401`, secrets are not accepted over plain HTTP | Your network is not listed as one that can be trusted with secrets. Use HTTPS, or ask whoever runs the server. **Then replace the secret,** because somebody may have seen it |
| `403`, not a subscriber, or not a publisher | You are who you say you are, but have no part in this. Ask whoever manages the channel |
| `404` in a script that used to work | The name is wrong, or the channel has moved |
