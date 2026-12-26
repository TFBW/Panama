# Looking after channels

Whoever is a **channel manager** of a group can do all of this for its channels. An administrator can
do it for any.

## Setting up a flow

On the page of the group, in this order:

1. **Add a channel.** "What it is for" matters most. In a few years, it will be all that anybody
   knows about it.
2. **Add a publisher** for each party that sends files. If you say how long it can go without
   sending anything, Panama notices when it goes quiet. With 200 sites on one channel, give each a
   publisher of its own, or one that is dead will never be missed.
3. **Add a subscription** for each party that wants the files.
4. **Tell them.** Panama does not. The page of each publisher and subscription has commands that you can
   send to whoever writes the script. They also need [a secret](accounts.md#secrets).

### Which kind of subscription

| They | Give them |
|---|---|
| Need every file | An ordinary one. Two parties that both need every file need one each |
| Share the work, each file going to one of them | One that is a queue, with all of their accounts on it |
| Only want to look, now and then | One that is a courtesy. No file is kept for it, and nobody asks when it stops |
| Have no account, such as customers | One for a [gateway](gateways.md), which they share |

It can also begin with a **backlog:** every file that the channel still has, and not only what comes from
now on. Neither that nor whether it is a courtesy can be changed later.

### From a file

The same can be written down, and applied as often as you like. Only what differs is changed, and
nothing is ever removed. This is a small one. [frobnicator.yaml](../../examples/frobnicator.yaml) uses more of what there is.

```yaml lab.yaml
groups:
  lab:
    title: The laboratory
    accounts:
      maker: {kind: system, title: The analyser}
      eli: {kind: system, title: Loads the database}
      worker: {kind: system, title: Any of the workers}
    channels:
      results:
        purpose: Results of the day's measurements, for whoever keeps or checks them
        team: Laboratory
        publishers:
          maker: {purpose: Sends results every night, team: Laboratory, accounts: [lab/maker], expected_gap_hours: 26}
        subscriptions:
          eli: {purpose: Loads them into the database, depends: The monthly report, team: Data, contact: Eli, accounts: [lab/eli]}
          look: {purpose: Curiosity, team: Data, accounts: [lab/eli], courtesy: true, backlog: true}
      jobs:
        purpose: Measurements that are still to be analysed
        team: Laboratory
        publishers:
          maker: {purpose: Submits measurements, team: Laboratory, accounts: [lab/maker]}
        subscriptions:
          workers: {purpose: Analyses them, team: Data, accounts: [lab/worker], queue: true}
```

```sh apply
panama apply --server http://panama.example:8481 --as admin.curlrc lab.yaml
```

## How long files are kept

| Setting | Means |
|---|---|
| **Keep every file for at least** | A promise. Until then, no file is deleted, even if everybody has it. It is 14 days unless you change it |
| **Delete files after** | A duty. By then the file is gone, even if somebody still wants it. Usually there is none |

Between the two, files stay for as long as there is room. The ones that everybody has collected go
first. **If only files that are promised are left, new ones are refused,** so do not promise more than the
disk can hold.

A subscription is late when a file has waited for half of the time that is promised. That leaves the
other half to sort it out.

## When something has stopped

The first page lists what needs attention, the most urgent first. Open the subscription:

1. **Read the record.** It says what the files are for, what depends on them, and whom to ask.
2. **Ask.** "Ask about it" has a message with all that they need to know. Copy it, and send it as you
   usually would.
3. **Record the answer,** below that:

| They say | Choose |
|---|---|
| It is broken, and we will fix it | "It is broken, and will be fixed". Alerts are silent until the day that you choose. **Files are still deleted when their time is up** |
| We do not need it any more | "It is not needed any more". The subscription ends, and your reason is kept |
| That is not us | "We are asking the wrong people", and put in who it is |

A publisher that has gone quiet works in the same way: its page says whom to ask.

**If a channel has no readers,** its files are published for nobody. Ask the publisher's team whether they
know.

## Closing a channel down

"Who would miss it", on the page of the channel, is whom to ask first. Then change its stage:

| Stage | Publishing | Collecting |
|---|---|---|
| **Active** | Yes | Yes |
| **Deprecated** | Yes, and everybody who uses it is told your notice | Yes, and they are told as well |
| **Closed** | No | Only what is there already |
| **Archived** | No | No. Only the record remains |

Write the notice for somebody who has never heard of you: say what to use instead, and from when. It
is sent to scripts too, which usually print it where somebody will see it.

You can go back from any of these, but archiving takes away whatever was still owed, and that does not come back.

## Names and sizes

A channel can insist on what its files are called, with a pattern. It can also build names itself, from
`{name}`, `{publisher}`, `{date}`, `{time}` and `{seq}`, which is a number that goes up by one with each
file. `{date}-{publisher}-{name}` is a good choice where many sites send files with the same name.

To move a channel to another server, see [Moving and copying](moving.md#one-channel).
