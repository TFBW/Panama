#!/bin/sh
# Tests Panama behind real proxies, with the settings in docs/guide/proxies.md. It needs
# nginx, haproxy, apache2 and squid, and skips any that is not there.
#
#   test/proxies.sh          (from the top of the repository)
set -eu
port=${PORT:-8693}; admin=$((port + 1)); front=$((port + 2)); forgetful=$((port + 3))
dir=$(mktemp -d); chmod 755 "$dir"
me=127.0.0.5; proxy=127.0.0.1    # this client's address, and that of every proxy
server=
trap 'stop_proxy; [ -z "$server" ] || kill "$server"; rm -rf "$dir"' EXIT
fail() { echo "FAILED: $*" >&2; exit 1; }
stop_proxy() { for p in "$dir"/*.pid; do [ -s "$p" ] && kill "$(cat "$p")" 2>/dev/null; rm -f "$p"; done; return 0; }
export NO_PROXY='*' no_proxy='*'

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
sed "s|believed_from: .*|believed_from: [$me via $proxy]|" examples/render-farm.yaml >"$dir/farm.yaml"
"$dir/panama" apply --as "$dir/admin.curlrc" --server "http://127.0.0.1:$admin" "$dir/farm.yaml" >"$dir/ignored"

# Settings from the guide, with the addresses changed.
settings() { sed -n "/^\`\`\`$1\$/,/^\`\`\`\$/p" docs/guide/proxies.md | sed "/^\`\`\`/d; s/10\.0\.0\.1:8480/127.0.0.1:$front/; s/10\.0\.0\.2:8480/127.0.0.1:$port/"; }
nginx_with() { { echo "user root; pid $dir/nginx.pid; error_log $dir/nginx.log; events {}"; echo "http { access_log off; client_body_temp_path $dir/body;"; cat; echo "}"; } >"$dir/nginx.conf"; nginx -c "$dir/nginx.conf" 2>"$dir/ignored" || fail "nginx: $(cat "$dir/ignored")"; }

# Sends a request as $me, by the proxy. $by is how to reach it.
ask() { curl -sS -m 20 --interface $me $by "$@"; }
check() {
  what=$1
  sleep 1
  [ "$(ask "$url/v1/-/util/source")" = "$me via $proxy" ] || fail "$what: $(ask "$url/v1/-/util/source")"
  for forged in 10.9.9.9 127.0.0.7 "10.9.9.9, 127.0.0.7"; do
    [ "$(ask -H "X-Forwarded-For: $forged" "$url/v1/-/util/source")" = "$me via $proxy" ] || fail "$what lets clients forge where they are"
  done
  ask -H 'Panama-Account: farm/worker' "$url/v1/~" | grep -q '"account":"farm/worker"' || fail "$what: it is not believed"
  curl -sS $by --interface 127.0.0.6 -H "X-Forwarded-For: $me" -H 'Panama-Account: farm/worker' "$url/v1/~" | grep -q "not believed from 127.0.0.6 via $proxy" || fail "$what: another client is believed"
  curl -sS --interface $me -H 'Panama-Account: farm/worker' "http://127.0.0.1:$port/v1/~" | grep -q "not believed from $me" || fail "it is believed without the proxy"
}

# A large file, broken off halfway and then finished, and one that is refused.
transfer() {
  what=$1
  printf 'header = "Panama-Account: farm/studio"\ninterface = "%s"\n' $me >"$dir/studio.curlrc"
  head -c 60000000 /dev/urandom >"$dir/file"
  fp="sha256-$(sha256sum <"$dir/file" | cut -d' ' -f1)-60000000"
  timeout 2 curl -sS -K "$dir/studio.curlrc" --limit-rate 15M -T "$dir/file" "$url/v1/~/staging/$fp" -o "$dir/ignored" 2>"$dir/ignored2" || :
  sleep 1
  held=$(curl -sS -K "$dir/studio.curlrc" "$url/v1/~/staging/$fp")
  [ "$held" -gt 10000000 ] && [ "$held" -lt 60000000 ] || fail "$what: $held bytes were kept"
  export PANAMA_URL="$url" PANAMA_CURL="$dir/studio.curlrc"
  client/panama.sh send "$dir/file" farm/scenes >"$dir/sent" || fail "$what: finishing the upload"
  printf 'header = "Panama-Account: farm/worker"\ninterface = "%s"\n' $me >"$dir/worker.curlrc"
  PANAMA_CURL="$dir/worker.curlrc"
  item=$(client/panama.sh claim farm/scenes/nodes | cut -f1)
  client/panama.sh get "$item" "$dir/copy" >"$dir/ignored"
  cmp "$dir/file" "$dir/copy" || fail "$what: the copy differs"
  client/panama.sh done "$item"
  printf 'header = "Panama-Account: farm/nobody"\ninterface = "%s"\n' $me >"$dir/nobody.curlrc"
  echo different >>"$dir/file"
  if PANAMA_CURL="$dir/nobody.curlrc" client/panama.sh stage "$dir/file" 2>"$dir/why"; then fail "$what: nobody could upload"; fi
  grep -q "farm/nobody is not believed from $me via $proxy" "$dir/why" || fail "$what: the reason was lost: $(cat "$dir/why")"
}

url="http://127.0.0.1:$front" by=
if command -v nginx >"$dir/ignored"; then
  settings nginx | nginx_with
  check nginx; transfer nginx; stop_proxy; sleep 1
  # If this ever fails, the guide's warning is out of date.
  echo "server { listen 127.0.0.1:$forgetful; location / { proxy_pass http://127.0.0.1:$port; } }" | nginx_with
  sleep 1
  curl -sS --interface 127.0.0.6 -H "X-Forwarded-For: $me" -H 'Panama-Account: farm/worker' "http://127.0.0.1:$forgetful/v1/~" | grep -q '"account":"farm/worker"' || fail "nginx no longer passes on what clients write"
  stop_proxy
  echo "ok: nginx, and what goes wrong without its settings"
else echo "skipped: nginx"; fi
if command -v haproxy >"$dir/ignored"; then
  settings haproxy >"$dir/haproxy.cfg"
  haproxy -f "$dir/haproxy.cfg" -D -p "$dir/haproxy.pid" >"$dir/ignored" 2>&1 || fail "haproxy: $(cat "$dir/ignored")"
  check haproxy; transfer haproxy; stop_proxy; sleep 1
  echo "ok: haproxy"
else echo "skipped: haproxy"; fi
if command -v apache2 >"$dir/ignored"; then
  m=/usr/lib/apache2/modules
  cat >"$dir/apache.conf" <<EOF
ServerRoot /etc/apache2
PidFile $dir/apache.pid
ErrorLog $dir/apache.log
ServerName x
Listen 127.0.0.1:$front
LoadModule mpm_event_module $m/mod_mpm_event.so
LoadModule authz_core_module $m/mod_authz_core.so
LoadModule proxy_module $m/mod_proxy.so
LoadModule proxy_http_module $m/mod_proxy_http.so
ProxyPass / http://127.0.0.1:$port/
EOF
  apache2 -f "$dir/apache.conf" 2>"$dir/ignored" || fail "apache: $(cat "$dir/ignored")"
  check apache; transfer apache; stop_proxy; sleep 1
  echo "ok: apache"
else echo "skipped: apache"; fi
if command -v squid >"$dir/ignored"; then
  mkdir -m 777 "$dir/squid"
  cat >"$dir/squid.conf" <<EOF
http_port 127.0.0.1:$front
acl everybody src all
http_access allow everybody
cache deny all
pid_filename $dir/squid/pid
cache_log $dir/squid/log
access_log none
coredump_dir $dir/squid
visible_hostname x
EOF
  squid -f "$dir/squid.conf" >"$dir/ignored" 2>&1 </dev/null || fail "squid: $(cat "$dir/ignored")"
  unset NO_PROXY no_proxy
  url="http://127.0.0.1:$port" by="-x http://127.0.0.1:$front --noproxy x"
  sleep 1; check squid
  export NO_PROXY='*' no_proxy='*'
  cp "$dir/squid/pid" "$dir/squid.pid"; stop_proxy
  echo "ok: squid"
else echo "skipped: squid"; fi
