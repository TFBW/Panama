#!/bin/sh
# Panama reference shell client. Needs curl, standard Unix tools, and either
# sha256sum or openssl to compute SHA-256.
#
#   panama.sh stage FILE                 upload to staging, continuing any interrupted
#                                        upload; prints the file's fingerprint
#   panama.sh publish FP CHANNEL...      publish a staged file; safe to repeat
#   panama.sh send FILE CHANNEL...       stage, then publish. Sending again publishes
#                                        again, so if it fails, do as the error says
#   panama.sh list SUB [AFTER]           list files waiting to be collected, or only
#                                        those after the one with the ID AFTER
#   panama.sh fetch SUB ID OUT           save a file; prints its fingerprint
#   panama.sh ack SUB ID FP              confirm safe receipt
#
# If the subscription is a courtesy, list always shows everything, and there is
# nothing to acknowledge. Remember the last ID, to see only what is new.
#
# If the subscription is a queue, claim a file, work on it, then say it is done:
#   panama.sh claim SUB [WAIT [WORKER]]  claim the oldest, waiting up to WAIT seconds;
#                                        prints nothing if there is nothing
#   panama.sh work                       list what you have claimed and not finished
#   panama.sh get ITEM OUT               save the file; prints its fingerprint
#   panama.sh done ITEM [FP]             finished; safe to repeat. With the fingerprint
#                                        from get, the server checks that it was right
#   panama.sh working SUB                see who has claimed what
#   panama.sh requeue SUB ID             put a file back in the queue
# claim, work and working print one line for each item. ITEM is the first field
# and ID the third.
#
# CHANNEL is group/channel. SUB is group/channel/subscription.
#
# PANAMA_URL is the server, such as https://panama.example:8480
# PANAMA_CURL is a curl configuration file that says who you are, readable only by you.
#   With a secret:       user = "group/account:secret"
#   With a certificate:  cert = "/path/client.crt"
#                        key = "/path/client.key"
#   With a private CA:   cacert = "/path/ca.crt"
#   Where the server believes you without proof:
#                        header = "Panama-Account: group/account"
#
# If a channel is on its way out, you are told so on standard error.
#
# Exit status: 1 refused by server, 2 usage, 4 network failure
set -eu
LC_ALL=C; export LC_ALL                    # so that A-Z means only that
: "${PANAMA_URL:?}" "${PANAMA_CURL:?}"
PANAMA_URL=${PANAMA_URL%/}
tmp=$(mktemp); headers=$(mktemp)
trap 'rm -f "$tmp" "$headers"' EXIT
retry="run the same command again"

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
  # -g stops curl from treating brackets in a filename as a pattern.
  code=$(curl -gsS -K "$PANAMA_CURL" -X "$m" -o "$o" -D "$headers" -w '%{http_code}' "$@" "$PANAMA_URL$t") ||
    { [ "$o" = "$tmp" ] || rm -f "$o"; echo "panama: transfer failed; $retry" >&2; exit 4; }
  case $code in
  2??) sed -n 's/^[Pp]anama-[Nn]otice: */panama: /p' "$headers" | tr -d '\r' >&2 ;;
  *) echo "panama: HTTP $code: $(cat "$o")" >&2; [ "$o" = "$tmp" ] || rm -f "$o"; exit 1 ;;
  esac
}

# rename replaces $name with something that the server accepts.
rename() {
  call GET "/v1/-/util/filename" "$tmp" -G --data-urlencode "text=$name"
  echo "panama: $name will be called $(cat "$tmp")" >&2
  name=$(cat "$tmp")
}
stage() {
  fp=$(fingerprint "$1")
  length=${fp##*-}
  name=${1##*/}
  case $name in
  [!A-Za-z0-9_]* | *[!A-Za-z0-9._~-]*) rename ;;
  *) [ ${#name} -le 200 ] || rename ;;
  esac
  target="/v1/~/staging/$fp?name=$name"
  # Ask first, and learn how much is there. If there is a proxy on the way, a refusal
  # of the content itself can get lost.
  call PUT "$target" "$tmp" -H "Content-Range: bytes */$length" -H 'Content-Length: 0'
  offset=$(cat "$tmp")
  if [ "$offset" = "already held" ]; then
    return
  elif [ "$offset" = "$length" ]; then      # all there, but not checked yet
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

[ $# -ge 2 ] || [ "${1:-}" = work ] || set -- help
case $1 in
stage)   stage "$2"; echo "$fp" ;;
publish) shift; publish "$@" ;;
send)    shift; stage "$1"; shift
         retry="the file is safely staged, so finish with: panama.sh publish $fp $*"
         publish "$fp" "$@" ;;
list)    call GET "$(sub "$2")/messages${3:+?after=$3}" "$tmp"; cat "$tmp" ;;
fetch)   call GET "$(sub "$2")/messages/$3/content" "$4.part"; mv "$4.part" "$4"; fingerprint "$4" ;;
ack)     call POST "$(sub "$2")/messages/$3/ack?fingerprint=$4" "$tmp"; cat "$tmp" ;;
claim)   retry="see what you have with: panama.sh work"
         call POST "$(sub "$2")/claim?wait=${3:-0}${4:+&worker=$4}" "$tmp"; cat "$tmp" ;;
work)    call GET "/v1/~/work" "$tmp"; cat "$tmp" ;;
get)     call GET "/v1/~/work/$2/content" "$3.part"; mv "$3.part" "$3"; fingerprint "$3" ;;
done)    call DELETE "/v1/~/work/$2${3:+?fingerprint=$3}" "$tmp" ;;
working) call GET "$(sub "$2")/work" "$tmp"; cat "$tmp" ;;
requeue) call POST "$(sub "$2")/messages/$3/requeue" "$tmp" ;;
*)       echo "usage: panama.sh stage|publish|send|list|fetch|ack|claim|work|get|done|working|requeue ..." >&2; exit 2 ;;
esac
