# Help

Panama moves files between systems, and keeps a record of each flow: who sends, who
collects, why, and whether it is still happening. If somebody stops collecting, it gets
noticed.

| You want to | Read |
|---|---|
| Get files that somebody sends | [Collecting files](collecting.md) |
| Send files | [Publishing files](publishing.md) |
| Set up a flow, find out why one has stopped, or close one down | [Looking after channels](channels.md) |
| Let somebody in, or keep them out | [Accounts and signing in](accounts.md) |
| Give files to people who have no account here | [Files for people without an account](gateways.md) |
| Run a server | [Running a server](server.md) |
| Write a program that uses Panama | [Using the API](api.md) |
| Know what a word means | [Terms](terms.md) |

## The idea in short

- Files go into a **channel**, such as `lab/results`. The first part is the group that it
  belongs to.
- Whoever sends them is a **publisher**, and whoever wants them has a **subscription**.
  Each has a record that says what it is for, and whom to ask about it.
- A subscription is **owed** every file from the time that it begins. A file stays on its list
  until somebody **confirms** that it arrived whole.
- Files are kept for as long as the channel promises, and then until their space is needed.
- When files wait for too long, or a publisher goes quiet, that is on the first page of
  this site, with whom to ask and what to say.

## Without a browser

All that you can do here, a program can do too. These pages are also there as plain text,
and so is [panama.sh](../../client/panama.sh), a small script that makes the usual things short:

```sh files
curl -sS -O http://panama.example:8480/files/panama.sh
curl -sS http://panama.example:8480/help/collecting.md | head -3
```
