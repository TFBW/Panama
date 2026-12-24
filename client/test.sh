#!/bin/sh
# Tests the program and the shell client together, using nothing but curl. It
# builds panama, runs it with example data, and interrupts it in various ways.
#
#   client/test.sh          (from the top of the repository)
#   SHELLS="dash bash" client/test.sh
set -eu
port=${PORT:-8493}
dir=$(mktemp -d)
pid=
trap 'stop; rm -rf "$dir"' EXIT
export PANAMA_URL="http://127.0.0.1:$port"
channel=isp-ops/frobnicator-logs

fail() { echo "FAILED: $*" >&2; cat "$dir/log" >&2; exit 1; }
start() {
  "$dir/panama" serve --data "$dir/data" --listen "127.0.0.1:$port" --min-free 1 2>>"$dir/log" & pid=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do curl -s -o "$dir/ignored" "$PANAMA_URL/" && return; sleep 0.3; done
  fail "the server did not start"
}
stop() { if [ -n "$pid" ]; then kill "${1:--TERM}" "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; pid=; fi; }
as() { PANAMA_CURL="$dir/data/example/$1.curlrc"; export PANAMA_CURL; }

go build -o "$dir/panama" ./cmd/panama
"$dir/panama" example --data "$dir/data" >"$dir/ignored"
start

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
stop
grep -q "level=ERROR" "$dir/log" && fail "errors were logged"
! grep -q "panama_" "$dir/log" || fail "a secret was logged"
