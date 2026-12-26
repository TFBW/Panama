#!/bin/sh
# Tests the program and the shell client together, using nothing but curl. It
# builds panama, runs it with examples/frobnicator.yaml, and interrupts it in various ways.
#
#   client/test.sh          (from the top of the repository)
#   SHELLS="dash bash" client/test.sh
set -eu
port=${PORT:-8493}
admin_port=$((port + 1))
metrics_port=$((port + 2))
dir=$(mktemp -d)
pid= pid2=
trap 'stop; [ -z "$pid2" ] || kill "$pid2"; rm -rf "$dir"' EXIT
export PANAMA_URL="http://127.0.0.1:$port"
channel=isp-ops/frobnicator-logs

fail() { echo "FAILED: $*" >&2; cat "$dir/log" >&2; exit 1; }
start() {
  "$dir/panama" serve --data "$dir/data" 2>>"$dir/log" & pid=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do curl -s -o "$dir/ignored" "$PANAMA_URL/" && return; sleep 0.3; done
  fail "the server did not start"
}
stop() { if [ -n "$pid" ]; then kill "${1:--TERM}" "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; pid=; fi; }
as() { PANAMA_CURL="$dir/$1.curlrc"; export PANAMA_CURL; }

go build -o "$dir/panama" ./cmd/panama
"$dir/panama" init --data "$dir/data" --admin it/admin --output "$dir/admin.curlrc" 2>"$dir/ignored"
[ "$(find "$dir/data" "$dir/admin.curlrc" -perm /077)" = "" ] || fail "other users can read something they should not"
if "$dir/panama" init --data "$dir/data" --admin it/other 2>"$dir/ignored"; then fail "init replaced a server"; fi
cat >"$dir/data/panama.yaml" <<EOF
transfer: {listen: "127.0.0.1:$port"}
management: {listen: "127.0.0.1:$admin_port"}
metrics: {listen: "127.0.0.1:$metrics_port"}
free_space_floor_percent: 1
EOF
start

# Set up an example through the management port, more than once.
as admin
manage() { command=$1; shift; "$dir/panama" "$command" --server "http://127.0.0.1:$admin_port" "$@"; }
manage apply examples/frobnicator.yaml --dry-run | grep -q '^7 created, .*nothing was done' || fail "apply --dry-run"
manage apply examples/frobnicator.yaml | grep -q '^7 created, 0 changed, 0 unchanged, 1 not' || fail "apply"
manage apply examples/frobnicator.yaml | grep -q '^0 created, 0 changed, 7 unchanged, 1 not' || fail "apply again"
manage secret isp-ops/site1 --output "$dir/site1.curlrc"
manage secret billing/loader >"$dir/loader.curlrc"
if manage secret billing/nobody --output "$dir/x" 2>"$dir/ignored" || [ -e "$dir/x" ]; then fail "a secret for nobody"; fi
# The way back in when an administrator loses theirs, while the server runs.
"$dir/panama" secret --data "$dir/data" it/admin --output "$dir/admin2.curlrc"
as admin2
manage apply examples/frobnicator.yaml >"$dir/ignored" || fail "the replacement secret does not work"
if curl -fsS -o "$dir/ignored" -K "$dir/admin2.curlrc" "$PANAMA_URL/v1/-/groups" 2>"$dir/ignored"; then fail "the transfer port allows management"; fi

for shell in ${SHELLS:-sh}; do
  panama() { "$shell" client/panama.sh "$@"; }
  head -c 200000000 /dev/urandom >"$dir/frob.log"

  # Kill the server without warning, partway through a slow upload.
  as site1
  { cat "$PANAMA_CURL"; echo 'limit-rate = "50M"'; } >"$dir/slow.curlrc"
  PANAMA_CURL="$dir/slow.curlrc" "$shell" client/panama.sh stage "$dir/frob.log" >"$dir/ignored" 2>&1 & client=$!
  sleep 2
  stop -KILL
  wait "$client" && fail "$shell: the interrupted upload claims to have worked"
  start
  fp="sha256-$(sha256sum <"$dir/frob.log" | cut -d' ' -f1)-200000000"
  held=$(curl -sS -K "$PANAMA_CURL" "$PANAMA_URL/v1/~/staging/$fp")
  [ "$held" -gt 0 ] && [ "$held" -lt 200000000 ] || fail "$shell: $held bytes were kept, which is not part of the file"

  # Finish it, publish it, and collect it.
  [ "$(panama stage "$dir/frob.log")" = "$fp" ] || fail "$shell: staging"
  sent=$(panama publish "$fp" $channel)
  [ "$(panama publish "$fp" $channel)" = "$sent" ] || fail "$shell: publishing was not repeatable"
  as loader
  id=$(panama list $channel/billing | cut -f1)
  [ "$(echo "$sent" | cut -f2)" = "$id" ] || fail "$shell: sent $sent but listed $id"
  got=$(panama fetch $channel/billing "$id" "$dir/copy")
  cmp "$dir/frob.log" "$dir/copy" || fail "$shell: the copy differs"
  if panama ack $channel/billing "$id" "sha256-$(printf %064d 0)-1" 2>"$dir/ignored"; then fail "$shell: a wrong fingerprint was accepted"; fi
  panama ack $channel/billing "$id" "$got" >"$dir/ignored"
  [ -z "$(panama list $channel/billing)" ] || fail "$shell: still owed after acknowledging"

  # Nothing acknowledged comes back after a crash.
  stop -KILL
  start
  [ -z "$(panama list $channel/billing)" ] || fail "$shell: owed again after a crash"
  echo "ok: $shell (resumed after $held bytes)"
done

# Files with awkward names arrive whole, under the names that the server gives.
as site1
send_as() {
  echo "$1" >"$dir/$1"
  got=$(client/panama.sh send "$dir/$1" $channel 2>"$dir/ignored" | cut -f3)
  [ "$got" = "$2" ] || fail "$1 was published as $got, not $2"
}
send_as 'sales&costs.csv' sales_costs.csv
send_as 'Q3 report (final).csv' Q3_report_final.csv
send_as 'x[1]{2}#+%41.csv' x_1_2_41.csv
send_as .hidden _.hidden
send_as "it's.txt" it_s.txt
long=$(printf 'n%.0s' $(seq 230))
send_as "$long.csv" "$(echo "$long" | cut -c1-196).csv"
echo x >"$dir/-x.csv"
(repo=$PWD; cd "$dir" && "$repo/client/panama.sh" send -x.csv $channel) 2>"$dir/ignored" | grep -q "_-x.csv" || fail "a name that looks like an option"
PANAMA_URL="$PANAMA_URL/" client/panama.sh stage "$dir/-x.csv" >"$dir/ignored" 2>&1 || fail "a slash after the address"

# If the reply to publishing is lost, sending again would publish it twice. The
# client must say how to finish instead. This curl loses the reply to every POST.
mkdir "$dir/bin"; real=$(command -v curl)
printf '#!/bin/sh\n"%s" "$@"; s=$?; case "$*" in *"-X POST"*) exit 56 ;; esac; exit $s\n' "$real" >"$dir/bin/curl"; chmod +x "$dir/bin/curl"
echo once >"$dir/once"
if (PATH="$dir/bin:$PATH"; client/panama.sh send "$dir/once" $channel) >"$dir/ignored" 2>"$dir/advice"; then fail "a lost reply was not noticed"; fi
advice=$(sed -n 's/.*finish with: panama.sh //p' "$dir/advice")
[ -n "$advice" ] || fail "no advice about a lost reply"
client/panama.sh $advice >"$dir/ignored"
as loader
[ "$(client/panama.sh list $channel/billing | grep -c "	once$")" -eq 1 ] || fail "a file was published twice"
if client/panama.sh fetch $channel/billing nope "$dir/none" 2>"$dir/ignored" || [ -e "$dir/none.part" ]; then fail "a refused fetch left something behind"; fi

# init must not lead to the loss of files that are already there.
mkdir -m 700 "$dir/old"; mkdir "$dir/old/files"
if "$dir/panama" init --data "$dir/old" --admin it/admin --output "$dir/y" 2>"$dir/ignored"; then fail "init over existing files"; fi
mkdir -m 755 "$dir/open"
if "$dir/panama" init --data "$dir/open" --admin it/admin --output "$dir/y" 2>"$dir/ignored"; then fail "init in a public directory"; fi

# Six workers share a queue of forty jobs. The first job claimed is abandoned,
# as if its worker had died, and the server is killed while the rest work.
cat >"$dir/queue.yaml" <<EOF
groups:
  isp-ops:
    channels:
      frobnicator-logs:
        subscriptions:
          jobs: {purpose: Testing, team: Tests, queue: true, accounts: [billing/loader]}
EOF
as admin2
manage apply "$dir/queue.yaml" >"$dir/ignored"
as site1
i=0; while [ $i -lt 40 ]; do i=$((i + 1)); echo "job $i" >"$dir/job-$i"; client/panama.sh send "$dir/job-$i" $channel >"$dir/ignored"; done
as loader
lost=$(client/panama.sh claim $channel/jobs 0 doomed)
mkdir "$dir/out"
worker() {
  while :; do
    if ! line=$(client/panama.sh claim $channel/jobs 2 "$1" 2>"$dir/ignored.$1"); then
      # The reply may have been lost, so look in the work area.
      sleep 0.5
      line=$(client/panama.sh work 2>"$dir/ignored.$1" | awk -F '\t' -v w="$1" '$7 == w' | head -n 1) || :
      [ -n "$line" ] || continue
    fi
    [ -n "$line" ] || return 0
    item=$(echo "$line" | cut -f1)
    until fp=$(client/panama.sh get "$item" "$dir/$1.job" 2>"$dir/ignored.$1"); do sleep 0.2; done
    sleep 0.1
    echo "$1" >>"$dir/out/$(sed 's/ /-/' "$dir/$1.job")"
    until client/panama.sh done "$item" "$fp" 2>"$dir/ignored.$1"; do sleep 0.2; done
  done
}
workers=
for w in w1 w2 w3 w4 w5 w6; do worker $w & workers="$workers $!"; done
sleep 0.7
stop -KILL
start
for w in $workers; do wait "$w" || fail "a worker failed"; done
[ "$(ls "$dir/out" | wc -l)" -eq 39 ] || fail "$(ls "$dir/out" | wc -l) of 39 jobs were done"
[ "$(cat "$dir"/out/* | wc -l)" -eq 39 ] || fail "some jobs were done twice"
[ "$(client/panama.sh working $channel/jobs)" = "$lost" ] || fail "the abandoned job is not the only one left"
client/panama.sh requeue $channel/jobs "$(echo "$lost" | cut -f3)"
if client/panama.sh done "$(echo "$lost" | cut -f1)" 2>"$dir/ignored"; then fail "a job that was taken away could be finished"; fi
worker w1
[ "$(cat "$dir"/out/* | wc -l)" -eq 40 ] && [ -z "$(client/panama.sh work)" ] || fail "the abandoned job was not done"
echo "ok: queue, shared by $(cat "$dir"/out/* | sort -u | wc -l) workers"

# Where they are believed, machines need no secrets.
as admin2
sed 's|believed_from: .*|believed_from: [127.0.0.1, 10.1.0.0/16 via 127.0.0.1]|' examples/render-farm.yaml >"$dir/farm.yaml"
manage apply "$dir/farm.yaml" >"$dir/ignored" || fail "the render farm"
manage apply "$dir/farm.yaml" | grep -q '^0 created, 0 changed' || fail "the render farm again"
[ "$(curl -sS "$PANAMA_URL/v1/-/util/source")" = 127.0.0.1 ] || fail "where a request comes from"
for who in farm/studio farm/worker isp-ops/site1 it/admin; do echo "header = \"Panama-Account: $who\"" >"$dir/$(basename "$who")-stated.curlrc"; done
as studio-stated
echo scene >"$dir/scene"
client/panama.sh send "$dir/scene" farm/scenes >"$dir/ignored"
as worker-stated
line=$(client/panama.sh claim farm/scenes/nodes 0 node1)
item=$(echo "$line" | cut -f1)
fp=$(client/panama.sh get "$item" "$dir/scene.got")
cmp "$dir/scene" "$dir/scene.got" || fail "the scene differs"
client/panama.sh done "$item" "$fp"
curl -sS -K "$PANAMA_CURL" -H "Accept-Language;" "$PANAMA_URL/v1/~" | grep -q "came from a browser" || fail "a browser was believed"
curl -sS -K "$PANAMA_CURL" -H "X-Forwarded-For: 10.9.9.9, 10.1.2.3" "$PANAMA_URL/v1/~" | grep -q '"account":"farm/worker"' || fail "a proxy was not believed"
curl -sS -K "$PANAMA_CURL" -H "X-Forwarded-For: 10.1.2.3, 10.9.9.9" "$PANAMA_URL/v1/~" | grep -q "not believed from 10.9.9.9 via 127.0.0.1" || fail "a client was believed through a proxy"
for who in site1 admin; do
  as $who-stated
  if client/panama.sh work 2>"$dir/ignored"; then fail "$who was believed without proof"; fi
done
echo "ok: a render farm without secrets"

# Somebody stops collecting, and it shows.
cat >"$dir/impatient.yaml" <<EOF
groups:
  isp-ops:
    channels:
      frobnicator-logs: {retention: {alert_after_days: 0.00001}}
EOF
metric() { curl -sS "http://127.0.0.1:$metrics_port/metrics" | grep "^$1{" | grep "\"$2\"" | sed 's/.* //'; }
api() { path=$1; shift; curl -sS -K "$PANAMA_CURL" "$@" "http://127.0.0.1:$admin_port/v1/$path"; }
as admin2
[ "$(metric panama_subscription_late billing)" = 0 ] || fail "billing is late already"
manage apply "$dir/impatient.yaml" | grep -q ' channel .*retention' || fail "changing how long is late"
manage apply "$dir/impatient.yaml" | grep -q '^0 created, 0 changed' || fail "changing it again"
[ "$(metric panama_subscription_late billing)" = 1 ] || fail "billing is not late"
[ "$(metric panama_subscription_late jobs)" = 0 ] || fail "jobs is late"
api $channel | grep -q '"min_days":30,' || fail "a change to part of retention changed the rest"
api $channel/subscriptions/billing | grep -q '"health":"late"' || fail "billing does not say that it is late"
api $channel/subscriptions/billing/follow-up | grep -q 'Subject: Does anyone still need the files' || fail "following up"
api $channel/notes | grep -q 'Changed by it/admin: alert after days was' || fail "a change left no note"
api isp-ops/-/metrics | grep -q '^panama_fetched_bytes_total{group="isp-ops",channel="frobnicator-logs",subscription="jobs"} [1-9]' || fail "metrics of one group"
curl -sS "http://127.0.0.1:$metrics_port/metrics" >"${METRICS:-$dir/metrics}"
before=$(date -u +%Y-%m-%dT%H:%M:%SZ)
api "~" >"$dir/ignored"
stop; start # which must record what it saw
seen=$(api it/-/accounts/admin | sed 's/.*"last_seen":"\([^"]*\)".*/\1/')
[ "$(printf '%s\n' "$seen" "$before" | sort | head -n 1)" = "$before" ] || fail "it/admin was last seen at $seen, not after $before"
echo "ok: silence is noticed"

# A file sent by mistake, a channel on its way out, and a subscription that ends.
as site1
echo wrong >"$dir/wrong.csv"
wrong=$(client/panama.sh send "$dir/wrong.csv" $channel | cut -f2)
api $channel/messages/$wrong/withdraw --json '{"reason":"Wrong month"}' | grep -q '"withdrawn_by":"isp-ops/site1"' || fail "withdrawing"
[ "$(find "$dir/data/files" -type f -name "*$(sha256sum <"$dir/wrong.csv" | cut -d' ' -f1)*" | wc -l)" = 0 ] || fail "a withdrawn file is still on the disk"
if client/panama.sh publish "$(client/panama.sh stage "$dir/wrong.csv" >"$dir/fp"; cat "$dir/fp")" $channel >"$dir/ignored"; then :; else fail "sending it anew"; fi
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {stage: deprecated, notice: Use the new one}}}}\n' >"$dir/old.yaml"
as admin2
manage apply "$dir/old.yaml" >"$dir/ignored"
as loader
client/panama.sh list $channel/billing 2>&1 >"$dir/ignored" | grep -qx "panama: $channel is deprecated. Use the new one" || fail "a subscriber was not warned"
api $channel/subscriptions/jobs/end --json '{"reason":"Testing is over"}' | grep -q '"ended":"' || fail "ending a subscription"
if client/panama.sh claim $channel/jobs 2>"$dir/advice" || ! grep -q "has ended" "$dir/advice"; then fail "working on a queue that has ended"; fi
# Somebody who comes later can have what is there already, or not.
as admin2
for b in true false; do
  printf 'groups: {isp-ops: {channels: {frobnicator-logs: {subscriptions: {backlog-%s: {purpose: P, team: T, backlog: %s, accounts: [billing/loader]}}}}}}\n' $b $b >"$dir/backlog.yaml"
  manage apply "$dir/backlog.yaml" >"$dir/ignored"
done
as loader
there=$(api "$channel/messages?limit=1000" | grep -o '"content_available":true' | wc -l)
got=$(client/panama.sh list $channel/backlog-true 2>"$dir/ignored" | wc -l)
[ "$there" -gt 1 ] && [ "$got" -eq "$there" ] || fail "a backlog has $got files, and the channel has $there"
[ -z "$(client/panama.sh list $channel/backlog-false 2>"$dir/ignored")" ] || fail "there is a backlog that nobody asked for"
# Whoever only looks sees the same, and it makes no difference to anything.
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {subscriptions: {look: {purpose: P, team: T, backlog: true, courtesy: true, accounts: [billing/loader]}}}}}}\n' >"$dir/look.yaml"
manage apply "$dir/look.yaml" >"$dir/ignored"
as loader
client/panama.sh list $channel/look >"$dir/looked" 2>"$dir/ignored"
[ "$(wc -l <"$dir/looked")" -eq "$there" ] || fail "whoever only looks sees $(wc -l <"$dir/looked") files, and the channel has $there"
first=$(head -1 "$dir/looked" | cut -f1)
fp=$(client/panama.sh fetch $channel/look "$first" "$dir/look" 2>"$dir/ignored")
[ "$fp" = "$(head -1 "$dir/looked" | cut -f2)" ] || fail "looking at a file gave $fp"
client/panama.sh ack $channel/look "$first" "$fp" 2>"$dir/said" && fail "a courtesy was acknowledged"
grep -q "courtesy" "$dir/said" || fail "acknowledging a courtesy says $(cat "$dir/said")"
[ "$(client/panama.sh list $channel/look "$first" 2>"$dir/ignored" | wc -l)" -eq $((there - 1)) ] || fail "listing what comes after a file"
api $channel/subscriptions/look/end --json '{"reason":"Testing is over"}' >"$dir/ignored"
for b in true false; do api $channel/subscriptions/backlog-$b/end --json '{"reason":"Testing is over"}' >"$dir/ignored"; done
as admin2
manage apply "$dir/queue.yaml" 2>&1 | grep -q "it ended at" || fail "apply did not notice that a subscription has ended"
echo "ok: endings"

# A naming policy, seen from the shell.
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {access: open, naming: {pattern: "[a-z]+[.]csv", template: "{publisher}-{date}-{name}", duplicates: refuse}}}}}\n' >"$dir/naming.yaml"
manage apply "$dir/naming.yaml" | grep -q "^changed channel .*access.*naming" || fail "the policy was not applied"
manage apply "$dir/naming.yaml" | grep -q "^0 created, 0 changed" || fail "applying it again changed something"
as site1
echo "named by policy" >"$dir/daily.csv"
want="sites-$(date -u +%Y-%m-%d)-daily.csv"
got=$(curl -sS -K "$PANAMA_CURL" "http://127.0.0.1:$port/v1/-/util/preview?channel=$channel&name=daily.csv")
[ "$got" = "$want" ] || fail "preview said $got"
got=$(client/panama.sh send "$dir/daily.csv" $channel | cut -f3)
[ "$got" = "$want" ] || fail "it was published as $got"
echo "again" >"$dir/daily.csv"
if client/panama.sh send "$dir/daily.csv" $channel 2>"$dir/refused" >&2; then fail "the same name was accepted twice"; fi
grep -q "has a file called $want already" "$dir/refused" || fail "the refusal says $(cat "$dir/refused")"
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {access: null, naming: null}}}}\n' >"$dir/naming.yaml"
manage apply "$dir/naming.yaml" >"$dir/ignored"
as_file="$dir/admin2.curlrc"
curl -sS -K "$as_file" "http://127.0.0.1:$admin_port/v1/-/settings" | grep -q '"free_space_floor_percent"' || fail "settings"
echo "ok: names by policy"

# Move the channel to another server, along with whatever is still owed.
as site1
echo "for the move" >"$dir/late.csv"
late=$(client/panama.sh send "$dir/late.csv" $channel | cut -f2)
as loader
owed=$(client/panama.sh list $channel/billing 2>"$dir/ignored" | wc -l)
[ "$owed" -gt 0 ] || fail "nothing is owed, so there is nothing to test"
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {stage: closed, notice: Moved}}}}\n' >"$dir/closed.yaml"
manage apply "$dir/closed.yaml" >"$dir/ignored"
manage export $channel --credentials --output "$dir/channel.json"
[ "$(find "$dir/channel.json" -perm /077)" = "" ] || fail "others can read the dump of a channel"
if manage export $channel --output "$dir/channel.json" 2>"$dir/ignored"; then fail "export replaced a file"; fi
if manage export isp-ops/nothing --output "$dir/nothing.json" 2>"$dir/ignored" || [ -e "$dir/nothing.json" ]; then fail "a failed export left a file"; fi
port2=$((port + 3)); admin_port2=$((port + 4))
"$dir/panama" init --data "$dir/data2" --admin it/boss --output "$dir/boss.curlrc" 2>"$dir/ignored"
printf 'transfer: {listen: "127.0.0.1:%s"}\nmanagement: {listen: "127.0.0.1:%s"}\nfree_space_floor_percent: 1\n' $port2 $admin_port2 >"$dir/data2/panama.yaml"
"$dir/panama" serve --data "$dir/data2" 2>>"$dir/log" & pid2=$!
sleep 1
there() { command=$1; shift; "$dir/panama" "$command" --server "http://127.0.0.1:$admin_port2" --as "$dir/boss.curlrc" "$@"; }
there import "$dir/channel.json" --dry-run | grep -q "^would have created channel $channel, with $owed messages" || fail "import --dry-run"
there import "$dir/channel.json" >"$dir/imported"
grep -q "^created account billing/loader" "$dir/imported" && grep -q "^$owed messages are owed, and $owed files" "$dir/imported" || fail "import: $(cat "$dir/imported")"
if there import "$dir/channel.json" 2>"$dir/ignored"; then fail "the same channel was imported twice"; fi
as loader # with the secret from the old server
if PANAMA_URL="http://127.0.0.1:$port2" client/panama.sh fetch $channel/billing "$late" "$dir/moved" 2>"$dir/ignored" >&2; then fail "a file that has yet to arrive"; fi
there fill $channel --from "http://127.0.0.1:$admin_port" --from-as "$dir/admin2.curlrc" | grep -q "^$owed files copied .*, 0 failed" || fail "fill"
there fill $channel --from "http://127.0.0.1:$admin_port" --from-as "$dir/admin2.curlrc" | grep -q "^0 files copied" || fail "filling it again"
PANAMA_URL="http://127.0.0.1:$port2" client/panama.sh fetch $channel/billing "$late" "$dir/moved" >"$dir/ignored" 2>&1
cmp "$dir/late.csv" "$dir/moved" || fail "the file that moved is different"
kill "$pid2"; wait "$pid2" || fail "the second server failed"; pid2=
echo "ok: a channel moved to another server, with $owed files"

# Dump the whole server while it runs, and make another of that.
"$dir/panama" dump --data "$dir/data" --output "$dir/server.dump"
[ "$(find "$dir/server.dump" -perm /077)" = "" ] || fail "others can read the dump of a server"
[ "$(find "$dir" -maxdepth 1 -name '.panama-dump-*')" = "" ] || fail "dump left something behind"
stop
if "$dir/panama" restore --data "$dir/data" "$dir/server.dump" 2>"$dir/ignored"; then fail "restore replaced a server"; fi
head -c 1000 "$dir/server.dump" >"$dir/short.dump"
if "$dir/panama" restore --data "$dir/data3" "$dir/short.dump" 2>"$dir/ignored" || [ "$(ls -A "$dir/data3")" != "" ]; then fail "part of a dump was restored"; fi
"$dir/panama" restore --data "$dir/data3" "$dir/server.dump" 2>"$dir/ignored"
cp -r "$dir/data/files" "$dir/data3/files"
"$dir/panama" restore --data "$dir/data4" "$dir/server.dump" 2>"$dir/ignored"
mv "$dir/data" "$dir/data0"
for n in 3 4; do
  mv "$dir/data$n" "$dir/data"
  : >"$dir/log.restored"; mv "$dir/log" "$dir/log.before"
  start
  cat "$dir/log" >"$dir/log.restored"; cat "$dir/log.before" "$dir/log.restored" >"$dir/log"
  line=$(grep 'restored from a dump' "$dir/log.restored") || fail "it did not notice that it was restored"
  as loader
  if [ $n = 3 ]; then
    case $line in *"missing=0") ;; *) fail "with its files: $line" ;; esac
    client/panama.sh fetch $channel/billing "$late" "$dir/again" >"$dir/ignored" 2>&1
    cmp "$dir/late.csv" "$dir/again" || fail "the file is different after restoring the server"
  else
    case $line in *"files=0 missing="[1-9]*) ;; *) fail "without its files: $line" ;; esac
    if client/panama.sh fetch $channel/billing "$late" "$dir/again" >"$dir/ignored" 2>&1; then fail "a file that is not there"; fi
  fi
  stop
  mv "$dir/data" "$dir/data$n"
done
mv "$dir/data0" "$dir/data"
start
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {stage: archived, notice: "Moved to https://new"}}}}\n' >"$dir/archived.yaml"
manage apply "$dir/archived.yaml" >"$dir/ignored"
as loader
client/panama.sh list $channel/billing 2>&1 | grep -q "Moved to https://new" || fail "subscribers are not told where it went: $(client/panama.sh list $channel/billing 2>&1)"
as site1
client/panama.sh send "$dir/late.csv" $channel 2>&1 | grep -q "Moved to https://new" || fail "publishers are not told where it went: $(client/panama.sh send "$dir/late.csv" $channel 2>&1)"
as admin2
printf 'groups: {isp-ops: {channels: {frobnicator-logs: {stage: active, notice: ""}}}}\n' >"$dir/open.yaml"
manage apply "$dir/open.yaml" >"$dir/ignored"
echo "ok: a whole server, dumped and restored"

# HTTPS, with certificates from a home-made CA, and none of the secrets above.
stop
ca() { command=$1; shift; examples/private-ca.sh "$command" "$dir/ca" "$@" >"$dir/ignored"; }
ca init "Test CA"
ca server 127.0.0.1 localhost
ca client isp-ops/site1; ca client billing/loader; ca client it/admin
cat >"$dir/data/panama.yaml" <<EOF
transfer:
  listen: "127.0.0.1:$port"
  certificate: ../ca/server.crt
  key: ../ca/server.key
management:
  listen: "127.0.0.1:$admin_port"
  certificate: ../ca/server.crt
  key: ../ca/server.key
  client_certificates: optional
metrics: {listen: "127.0.0.1:$metrics_port"}
client_cas:
  - {name: test, certificate: ../ca/ca.crt, revocation_list: ../ca/ca.crl}
free_space_floor_percent: 1
EOF
with_certificate() { printf 'cert = "%s"\nkey = "%s"\ncacert = "%s"\n' "$dir/ca/$1.crt" "$dir/ca/$1.key" "$dir/ca/ca.crt"; }
for c in isp-ops.site1 billing.loader it.admin; do with_certificate $c >"$dir/$c.curlrc"; done
{ cat "$dir/admin2.curlrc"; echo "cacert = \"$dir/ca/ca.crt\""; } >"$dir/admin3.curlrc"
"$dir/panama" serve --data "$dir/data" 2>>"$dir/log" & pid=$!
sleep 1
PANAMA_URL="https://127.0.0.1:$port"; admin_url="https://127.0.0.1:$admin_port"
cat >"$dir/certificates.yaml" <<EOF
groups:
  isp-ops: {accounts: {site1: {certificates: [{title: Test CA, ca: test, subject: "CN=site1,O=isp-ops"}]}}}
  billing: {accounts: {loader: {certificates: [{title: Test CA, ca: test, subject: "CN=loader,O=billing"}]}}}
  it: {accounts: {admin: {certificates: [{title: Test CA, ca: test, subject: "CN=admin,O=it"}]}}}
EOF
as admin3
"$dir/panama" apply --server "$admin_url" "$dir/certificates.yaml" | grep -q '^3 created' || fail "registering certificates"
as it.admin
"$dir/panama" apply --server "$admin_url" "$dir/certificates.yaml" | grep -q '^0 created, 0 changed, 9 unchanged' || fail "managing with a certificate"
# Correcting a certificate leaves the old one registered, and that must be said. The
# rest is only counted, unless somebody asks.
printf 'groups: {isp-ops: {accounts: {site1: {certificates: [{title: Corrected, ca: test, subject: "CN=site9,O=isp-ops"}]}}}}\n' >"$dir/corrected.yaml"
"$dir/panama" apply --server "$admin_url" --dry-run "$dir/corrected.yaml" >"$dir/said"
[ "$(grep -c '^not in the file' "$dir/said")" = 1 ] && grep -q '^not in the file, but still registered: certificate "Test CA" of account isp-ops/site1$' "$dir/said" && grep -q 'add --unlisted' "$dir/said" || fail "a correction says $(cat "$dir/said")"
"$dir/panama" apply --server "$admin_url" --dry-run --unlisted "$dir/corrected.yaml" >"$dir/said"
grep -q '^not in the file: group billing$' "$dir/said" && ! grep -q 'add --unlisted' "$dir/said" || fail "--unlisted says $(cat "$dir/said")"

# Everything agrees which version this is.
version=$("$dir/panama" version | cut -d' ' -f2)
[ "$(curl -sS -K "$PANAMA_CURL" "$PANAMA_URL/v1/-/util/version")" = "$version" ] || fail "the API gives another version than $version"
curl -sS "http://127.0.0.1:$metrics_port/metrics" >"$dir/metrics"
grep -qF "panama_build_info{version=\"$version\"} 1" "$dir/metrics" || fail "the metrics do not give version $version"
grep -qF "msg=starting version=$version" "$dir/log" || fail "the log does not give version $version"
as isp-ops.site1
echo "over HTTPS" >"$dir/secure.txt"; cat "$dir/frob.log" >>"$dir/secure.txt"
sent=$(client/panama.sh send "$dir/secure.txt" $channel | cut -f2)
as billing.loader
client/panama.sh ack $channel/billing "$sent" "$(client/panama.sh fetch $channel/billing "$sent" "$dir/copy")" >"$dir/ignored"
cmp "$dir/secure.txt" "$dir/copy" || fail "the copy differs over HTTPS"

# What people are told when something is wrong with a certificate.
says() {
  what=$1 want=$2; shift 2
  got=$(curl -sS "$@" 2>&1) || :
  case $got in *"$want"*) ;; *) fail "$what: it says: $got" ;; esac
}
says "HTTP to HTTPS" "HTTPS server" "http://127.0.0.1:$port/v1/~"
says "nothing" "client certificate" --cacert "$dir/ca/ca.crt" "$PANAMA_URL/v1/~"
openssl req -new -config "$dir/ca/ca.cnf" -key "$dir/ca/isp-ops.site1.key" -subj /O=isp-ops/CN=site1 -out "$dir/csr"
openssl ca -config "$dir/ca/ca.cnf" -batch -notext -startdate 200101000000Z -enddate 210101000000Z -in "$dir/csr" -out "$dir/ca/old.crt" 2>"$dir/ignored"
for version in 1.2 1.3; do
  says "expired, TLS $version" 'certificate "CN=site1,O=isp-ops" expired on 1 January 2021' \
    --tls-max $version --cacert "$dir/ca/ca.crt" --cert "$dir/ca/old.crt" --key "$dir/ca/isp-ops.site1.key" "$PANAMA_URL/v1/~"
done
says "another CA" "not from a CA" -K "$dir/isp-ops.site1.curlrc" --cert "$(examples/private-ca.sh init "$dir/ca2" "Test CA" >"$dir/ignored"; examples/private-ca.sh client "$dir/ca2" isp-ops/site1)" --key "$dir/ca2/isp-ops.site1.key" "$PANAMA_URL/v1/~"
if curl -sS -o "$dir/ignored" "$PANAMA_URL/v1/-/util/time" 2>"$dir/ignored"; then fail "curl trusts a CA it does not know"; fi

# Renewing and revoking need no restart, and do not disturb each other.
old=$(openssl x509 -in "$dir/ca/server.crt" -noout -serial)
cp "$dir/ca/isp-ops.site1.crt" "$dir/stolen.crt"; cp "$dir/ca/isp-ops.site1.key" "$dir/stolen.key"
ca client isp-ops/site1; ca server 127.0.0.1 localhost; ca revoke "$dir/stolen.crt"
sleep 11
new=$(echo | openssl s_client -connect "127.0.0.1:$port" 2>"$dir/ignored" | openssl x509 -noout -serial)
[ "$new" != "$old" ] && [ "$new" = "$(openssl x509 -in "$dir/ca/server.crt" -noout -serial)" ] || fail "the server did not notice its new certificate"
says "revoked" "was revoked by its CA" --cacert "$dir/ca/ca.crt" --cert "$dir/stolen.crt" --key "$dir/stolen.key" "$PANAMA_URL/v1/~"
says "renewed" '"method":"certificate"' -K "$dir/isp-ops.site1.curlrc" "$PANAMA_URL/v1/~"
curl -sS "http://127.0.0.1:$metrics_port/metrics" >"$dir/metrics"
grep -q '^panama_server_certificate_expiry_timestamp_seconds{port="transfer"} [1-9]' "$dir/metrics" || fail "when the server's certificate expires"
echo "ok: HTTPS, with certificates"

stop
grep -q "level=ERROR" "$dir/log" && fail "errors were logged"
! grep -q "panama_" "$dir/log" || fail "a secret was logged"
