#!/bin/sh
# Tests the gateway in docs/guide/gateways.md, with a real nginx and a small web site
# that decides who may in. It needs nginx and python3.
#
#   test/gateway.sh          (from the top of the repository)
set -eu
port=${PORT:-8693}; admin=$((port + 1)); front=$((port + 2)); site=$((port + 3))
dir=$(mktemp -d); chmod 755 "$dir"
server= website=
trap '[ ! -s "$dir/nginx.pid" ] || kill "$(cat "$dir/nginx.pid")"; for p in $server $website; do kill "$p"; done; rm -rf "$dir"' EXIT
fail() { echo "FAILED: $*" >&2; exit 1; }
export NO_PROXY='*' no_proxy='*'
messages="http://127.0.0.1:$port/v1/lab/results/subscriptions/portal/messages"

go build -o "$dir/panama" ./cmd/panama
"$dir/panama" init --data "$dir/data" --admin it/admin --output "$dir/admin.curlrc" 2>"$dir/ignored"
cat >"$dir/data/panama.yaml" <<EOF
transfer: {listen: "127.0.0.1:$port"}
management: {listen: "127.0.0.1:$admin"}
metrics: {listen: ""}
free_space_floor_percent: 1
EOF
"$dir/panama" serve --data "$dir/data" 2>"$dir/log" & server=$!
sleep 1
manage() { "$dir/panama" "$@" --as "$dir/admin.curlrc" --server "http://127.0.0.1:$admin"; }
cat >"$dir/lab.yaml" <<EOF
groups:
  lab:
    accounts: {maker: {kind: system}}
    channels:
      results: {purpose: Test, team: Test, publishers: {maker: {purpose: Test, team: Test, accounts: [lab/maker]}}}
EOF
from_guide() { sed -n "/^\`\`\`$1\$/,/^\`\`\`\$/p" docs/guide/gateways.md | sed "/^\`\`\`/d"; }
# The gateway has an address of its own, so that no other request is believed.
from_guide "yaml portal.yaml" | sed 's/10\.0\.0\.3/127.0.0.3/' >"$dir/portal.yaml"
for f in lab portal; do manage apply "$dir/$f.yaml" >"$dir/ignored"; done
manage secret lab/maker --output "$dir/maker.curlrc" 2>"$dir/ignored"

head -c 50000000 /dev/urandom >"$dir/large.bin"
id=$(PANAMA_URL="http://127.0.0.1:$port" PANAMA_CURL="$dir/maker.curlrc" client/panama.sh send "$dir/large.bin" lab/results | cut -f2)

# A site that knows whoever has the right cookie, and notes what it was asked.
cat >"$dir/site.py" <<'EOF'
import http.server, sys
class Site(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        known = "session=known" in (self.headers["Cookie"] or "")
        self.send_response(200 if self.path != "/may-in" or known else 403)
        self.end_headers()
        self.wfile.write(b"the site itself\n")
    def log_message(self, *args):
        print(self.path, self.headers["X-Original-URI"], flush=True)
http.server.ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Site).serve_forever()
EOF
python3 "$dir/site.py" "$site" >"$dir/asked" & website=$!

{ echo "user root; pid $dir/nginx.pid; error_log $dir/nginx.log; events {}"
  echo "http { access_log off; client_body_temp_path $dir/body; proxy_bind 127.0.0.3;"
  from_guide nginx | sed "s/10\.0\.0\.3:80/127.0.0.1:$front/; s/10\.0\.0\.2:8480/127.0.0.1:$port/; s/10\.0\.0\.4:8000/127.0.0.1:$site/"
  echo "}"; } >"$dir/nginx.conf"
nginx -c "$dir/nginx.conf" 2>"$dir/ignored" || fail "nginx: $(cat "$dir/ignored")"
sleep 1

link="http://127.0.0.1:$front/results/$id/large.bin"
# Asks as a browser does, and prints the status.
who=known
ask() { curl -sS -m 30 -o "$dir/got" -D "$dir/headers" -w '%{http_code}' -H 'Accept-Language: en' -H 'Sec-Fetch-Site: same-origin' -H "Cookie: session=$who" "$@"; }
want() { [ "$2" = "$3" ] || fail "$1: $3 $(head -c 300 "$dir/got")"; }

want "somebody who may in" 200 "$(ask "$link")"
cmp "$dir/large.bin" "$dir/got" || fail "the file differs"
grep -qi '^content-disposition: attachment; filename="large.bin"' "$dir/headers" || fail "it is not a download: $(cat "$dir/headers")"
grep -q "^/may-in /results/$id/large.bin" "$dir/asked" || fail "the site was not told what for: $(cat "$dir/asked")"
want "part of the file" 206 "$(ask -H 'Range: bytes=100-199' "$link")"
[ "$(wc -c <"$dir/got")" -eq 100 ] || fail "the part is of the wrong size"
want "somebody who may not" 403 "$(who=stranger; ask "$link")"
want "the site" 200 "$(ask "http://127.0.0.1:$front/")"
echo "ok: files, for whoever the site lets in"

want "what a visitor adds" 200 "$(ask -H 'Panama-Account: lab/maker' -H 'Authorization: Basic bGFiL21ha2VyOng=' -H 'X-Forwarded-For: 10.9.9.9' "$link")"
grep 'account=portal/customers' "$dir/log" | grep -q 'identity=stated' || fail "it was not the gateway's account: $(tail -3 "$dir/log")"
if grep -q 'account=lab/maker identity=stated\|10\.9\.9\.9' "$dir/log"; then fail "something that the visitor wrote got through"; fi
want "sending something" 403 "$(ask -d something "$link")"
want "an ID that is not there" 404 "$(ask "http://127.0.0.1:$front/results/00000000000000000000000000/x")"
if ! grep -q "<h1>404 Not Found" "$dir/got"; then fail "the visitor reads what Panama says: $(cat "$dir/got")"; fi
want "without the gateway" 401 "$(curl -sS -o "$dir/got" -w '%{http_code}' -H 'Panama-Account: portal/customers' "$messages")"
echo "ok: nothing that a visitor adds"

# If the gateway is no longer believed, the visitor does not get the 401, for which a
# browser would ask for a password.
printf 'groups: {portal: {accounts: {customers: {believed_from: [127.0.0.9]}}}}\n' >"$dir/no.yaml"
manage apply "$dir/no.yaml" >"$dir/ignored"
want "a gateway that is not believed" 502 "$(ask "$link")"
if grep -qi "panama\|portal\|believed" "$dir/got"; then fail "the visitor reads why: $(cat "$dir/got")"; fi

# If this ever fails, the guide's warning is too strong.
printf 'groups: {portal: {accounts: {customers: {believed_from: [127.0.0.3]}}}}\n' >"$dir/yes.yaml"
manage apply "$dir/yes.yaml" >"$dir/ignored"
want "it is believed again" 200 "$(ask "$link")"
kill "$(cat "$dir/nginx.pid")"; sleep 1
sed -i.old 's/proxy_pass_request_headers off;//' "$dir/nginx.conf"
nginx -c "$dir/nginx.conf" 2>"$dir/ignored"; sleep 1
want "a gateway that passes the request on" 502 "$(ask "$link")"
tail -1 "$dir/log" | grep -q "came from a browser" || fail "it was refused for another reason: $(tail -1 "$dir/log")"
echo "ok: what goes wrong"
