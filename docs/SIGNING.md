# Deferred: signed requests and responses

**Not part of version 1. [Agreed 2026-12-24]** Client certificates were chosen instead. This is kept because the design was tested and worked, and nothing else covers one case: proving identity over an untrusted network without HTTPS.

If it is ever revived, it becomes one more method in the authentication module. The `Panama` scheme in the `Authorization` header is reserved for it.

## Requests

For use over an untrusted network without HTTPS. The account's machine holds a private RSA key and the server stores only the public key. Enrolment sends nothing secret, and a stolen server database contains no usable keys. A shared-secret scheme was rejected because `openssl dgst -hmac` exposes the secret in the process list.

The client signs these lines with RSA and SHA-256 (PKCS #1 v1.5), each ending in a newline:

```
PANAMA1-REQUEST
{server name}
{group}/{account}
{method}
{path and query, exactly as sent}
{Unix time}
{random nonce}
{SHA-256 of the content, in hex}
```

and sends:

```
Authorization: Panama account={group}/{account},ts={time},nonce={nonce},sha256={hash},sig={base64}
```

For an upload, the hash is that of the **whole file**, even when resuming, and must agree with the fingerprint. Otherwise it is that of the request body.

The server rejects times more than 5 minutes out, and any nonce already accepted from that account. Nonces must survive a restart for as long as they could be replayed. Only the server's clock and the client's need to agree; no outside time source is required. `GET /v1/-/util/time` is unsigned, and helps diagnose a bad clock.

## Responses

The server signs its responses to signed requests, over these lines:

```
PANAMA1-RESPONSE
{status code}
{nonce from the request}
{SHA-256 of the content, in hex}
```

sent as `Panama-Content-SHA256` and `Panama-Signature`. For a range, the hash is that of the whole file. Clients should check this against a copy of the server's public key installed at enrolment.

## Tested

On 2026-12-23, against a throwaway server: replayed, altered and 15-minute-old requests were refused, and the client rejected responses signed by the wrong key.

## Client script as tested

```sh
#!/bin/sh
# Panama reference shell client: signed requests over plain HTTP.
# Needs only curl, openssl and standard Unix tools. See SPEC.md, sections 6 and 7.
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
# PANAMA_ACCOUNT is group/account.
#
# Exit status: 1 refused by server, 2 usage, 3 response not trustworthy, 4 network failure
set -eu
: "${PANAMA_URL:?}" "${PANAMA_SERVER:?}" "${PANAMA_ACCOUNT:?}" "${PANAMA_KEY:?}" "${PANAMA_SERVER_PUB:?}"
EMPTY=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
tmp=$(mktemp -d)
trap 'rm -f "$tmp/h" "$tmp/s" "$tmp/b"; rmdir "$tmp"' EXIT

sha() { openssl dgst -sha256 <"$1" | sed 's/^.*= *//'; }
fingerprint() { echo "sha256-$(sha "$1")-$(wc -c <"$1" | tr -d ' ')"; }
sub() { echo "/v1/${1%/*}/subscriptions/${1##*/}"; }
hdr() { tr -d '\r' <"$tmp/h" | awk -v k="$1:" 'tolower($1) == tolower(k) { v = $2 } END { print v }'; }

# call METHOD TARGET CONTENT_SHA256 OUTFILE [curl args...]
call() {
  m=$1 t=$2 h=$3 o=$4; shift 4
  ts=$(date +%s); nonce=$(openssl rand -hex 16)
  sig=$(printf '%s\n' PANAMA1-REQUEST "$PANAMA_SERVER" "$PANAMA_ACCOUNT" "$m" "$t" "$ts" "$nonce" "$h" |
    openssl dgst -sha256 -sign "$PANAMA_KEY" | openssl base64 -A)
  : >"$o"
  code=$(curl -sS -X "$m" -D "$tmp/h" -o "$o" -w '%{http_code}' \
    -H "Authorization: Panama account=$PANAMA_ACCOUNT,ts=$ts,nonce=$nonce,sha256=$h,sig=$sig" \
    "$@" "$PANAMA_URL$t") || { echo "panama: transfer failed; run the same command again" >&2; exit 4; }
  want=$(hdr Panama-Content-SHA256)
  hdr Panama-Signature | tr -d '\n' | openssl base64 -d -A >"$tmp/s"
  printf '%s\n' PANAMA1-RESPONSE "$code" "$nonce" "$want" |
    openssl dgst -sha256 -verify "$PANAMA_SERVER_PUB" -signature "$tmp/s" >/dev/null 2>&1 ||
    { echo "panama: response not signed by the expected server" >&2; exit 3; }
  got=$(sha "$o")
  [ "$got" = "$want" ] || { echo "panama: content hash mismatch" >&2; exit 3; }
  case $code in 2??) ;; *) echo "panama: HTTP $code: $(cat "$o")" >&2; exit 1 ;; esac
}

stage() {
  fp=$(fingerprint "$1"); sum=${fp#*-}; sum=${sum%-*}
  call GET "/v1/~/staging/$fp" "$EMPTY" "$tmp/b"
  offset=$(cat "$tmp/b")
  target="/v1/~/staging/$fp?name=$(basename "$1")"
  if [ "$offset" = "${fp##*-}" ]; then      # already held, so send no content
    call PUT "$target" "$sum" "$tmp/b" -H 'Content-Length: 0'
  elif [ "$offset" -gt 0 ]; then
    call PUT "$target" "$sum" "$tmp/b" -C "$offset" -T "$1"
  else
    call PUT "$target" "$sum" "$tmp/b" -T "$1"
  fi
}
publish() {
  target="/v1/~/staging/$1/publish"; shift; sep='?'
  for c in "$@"; do target="$target${sep}channel=$c"; sep='&'; done
  call POST "$target" "$EMPTY" "$tmp/b"
  cat "$tmp/b"
}

[ $# -ge 2 ] || set -- help
case $1 in
stage)   stage "$2"; echo "$fp" ;;
publish) shift; publish "$@" ;;
send)    shift; stage "$1"; shift; publish "$fp" "$@" ;;
list)    call GET "$(sub "$2")/messages" "$EMPTY" "$tmp/b"; cat "$tmp/b" ;;
fetch)   call GET "$(sub "$2")/messages/$3/content" "$EMPTY" "$4.part"; mv "$4.part" "$4"; fingerprint "$4" ;;
ack)     call POST "$(sub "$2")/messages/$3/ack?fingerprint=$4" "$EMPTY" "$tmp/b"; cat "$tmp/b" ;;
*)       echo "usage: panama.sh stage|publish|send|list|fetch|ack ..." >&2; exit 2 ;;
esac
```
