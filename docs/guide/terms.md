# Terms

## Who and what

| Term | Means |
|---|---|
| **Group** | An organisation, or a part of one. It is the first part of every name |
| **Account** | A person or a system that Panama knows |
| **Channel** | A named stream of files of one kind, such as `lab/results` |
| **Publisher** | A record that lets accounts send files to a channel, and says why |
| **Subscription** | A record that lets accounts collect files from a channel, and says why. It is owed every file from when it began |
| **Queue** | A subscription whose workers share the files, each going to only one of them |
| **Courtesy** | A subscription that only shows what the channel has. It is owed nothing |
| **Backlog** | The files that a channel had already, when a subscription was made that begins with them |
| **Message** | One file, as it was published to one channel |
| **Staging area** | Where your files are before you publish them. Only you can see it |
| **Fingerprint** | A file's hash and length, such as `sha256-9f86...-4`. Two files with the same fingerprint are the same |
| **Secret** | What a program uses in place of a password |
| **Channel manager** | An account that looks after the channels of one group |
| **Administrator** | An account that can do anything |

## How a subscription is doing

| Term | Means |
|---|---|
| **Current** | Files are being collected, and none has waited for too long |
| **Nothing yet** | It has never collected anything, but no file has waited for too long either |
| **Late** | A file has waited for longer than the channel allows, which is usually half of the time that files are kept. Somebody should ask |
| **Missing data** | A file was deleted before anybody collected it. This stays until something newer is collected |
| **Only looks** | It is a courtesy. Nothing waits for it, and nobody is told if it stops |
| **Silenced** | Somebody knows about it already, so there are no alerts until the day that they chose |

## How a publisher is doing

| Term | Means |
|---|---|
| **Overdue** | It has sent nothing for longer than its record says is normal |

## What became of a file

| Term | Means |
|---|---|
| **Waiting** | Nobody has collected it for this subscription yet |
| **Fetched, but never confirmed** | Somebody downloaded it, but did not say that it arrived whole. Their script may be failing halfway |
| **Being worked on** | Somebody took it from the queue, and has not said that it is done |
| **Collected** | Somebody has it, and proved that it is whole |
| **Deleted before it was collected** | Its time was up, or its space was needed, and nobody had come for it |
| **No longer owed** | The subscription ended, or the file was withdrawn, before anybody collected it |

## Columns

| Term | Means |
|---|---|
| **Last collected** | When a file was last confirmed, and for a courtesy, when one was last downloaded |
| **Waiting (number)** | How many files the subscription is owed and has not confirmed |
| **Last seen** | When the account last did anything. It can be half a minute behind |
| **Last used** | When somebody last signed in with this secret or certificate |
| **Subscriptions (number)** | How many are owed the channel's files. Courtesies do not count |

## Stages of a channel

| Term | Means |
|---|---|
| **Active** | It works as usual |
| **Deprecated** | It still works, but everybody who uses it is told to move |
| **Closed** | It takes no more files. What is there can still be collected |
| **Archived** | Only the record remains |
