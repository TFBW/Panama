#!/bin/sh
# Panama reference shell client. Needs curl, standard Unix tools, and either
# sha256sum or openssl to compute SHA-256.
#
#   panama.sh stage FILE                 upload to staging, continuing any interrupted
#                                        upload; prints the file's fingerprint
#   panama.sh publish FP CHANNEL...      publish a staged file; safe to repeat
#   panama.sh send FILE CHANNEL...       stage, then publish
#   panama.sh list SUB                   list files waiting to be collected
#   panama.sh fetch SUB ID OUT           save a file; prints its fingerprint
#   panama.sh ack SUB ID FP              confirm safe receipt
#
# CHANNEL is group/channel. SUB is group/channel/subscription.
#
# PANAMA_URL is the server, such as https://panama.example:8480
# PANAMA_CURL is a curl configuration file that says who you are, readable only by you.
#   With a secret:       user = "group/account:secret"
#   With a certificate:  cert = "/path/client.crt"
#                        key = "/path/client.key"
#   With a private CA:   cacert = "/path/ca.crt"
#
# Exit status: 1 refused by server, 2 usage, 4 network failure
set -eu
: "${PANAMA_URL:?}" "${PANAMA_CURL:?}"
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT

fingerprint() {
  if command -v sha256sum >/dev/null 2>&1; then
    sum=$(sha256sum <"$1" | cut -d' ' -f1)
  else
    sum=$(openssl dgst -sha256 <"$1" | sed 's/^.*= *//')
  fi
  echo "sha256-$sum-$(wc -c <"$1" | tr -d ' ')"
}
sub() { echo "/v1/${1%/*}/subscriptions/${1##*/}"; }

# call METHOD TARGET OUTFILE [curl args...]
call() {
  m=$1 t=$2 o=$3; shift 3
  code=$(curl -sS -K "$PANAMA_CURL" -X "$m" -o "$o" -w '%{http_code}' "$@" "$PANAMA_URL$t") ||
    { echo "panama: transfer failed; run the same command again" >&2; exit 4; }
  case $code in 2??) ;; *) echo "panama: HTTP $code: $(cat "$o")" >&2; exit 1 ;; esac
}

stage() {
  fp=$(fingerprint "$1")
  call GET "/v1/~/staging/$fp" "$tmp"
  offset=$(cat "$tmp")
  target="/v1/~/staging/$fp?name=$(basename "$1")"
  if [ "$offset" = "${fp##*-}" ]; then      # already held, so send no content
    call PUT "$target" "$tmp" -H 'Content-Length: 0'
  elif [ "$offset" -gt 0 ]; then
    call PUT "$target" "$tmp" -C "$offset" -T "$1"
  else
    call PUT "$target" "$tmp" -T "$1"
  fi
}
publish() {
  target="/v1/~/staging/$1/publish"; shift; sep='?'
  for c in "$@"; do target="$target${sep}channel=$c"; sep='&'; done
  call POST "$target" "$tmp"
  cat "$tmp"
}

[ $# -ge 2 ] || set -- help
case $1 in
stage)   stage "$2"; echo "$fp" ;;
publish) shift; publish "$@" ;;
send)    shift; stage "$1"; shift; publish "$fp" "$@" ;;
list)    call GET "$(sub "$2")/messages" "$tmp"; cat "$tmp" ;;
fetch)   call GET "$(sub "$2")/messages/$3/content" "$4.part"; mv "$4.part" "$4"; fingerprint "$4" ;;
ack)     call POST "$(sub "$2")/messages/$3/ack?fingerprint=$4" "$tmp"; cat "$tmp" ;;
*)       echo "usage: panama.sh stage|publish|send|list|fetch|ack ..." >&2; exit 2 ;;
esac
