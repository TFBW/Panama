#!/bin/sh
# A small private CA, for a server's certificate and for clients'. It needs only
# openssl. See docs/guide/certificates.md.
#
#   private-ca.sh init DIR NAME             make a CA. Keep DIR private: whoever has
#                                           ca.key can pretend to be any client
#   private-ca.sh server DIR HOST...        make server.crt and server.key, for the names
#                                           or IP addresses that clients will connect to
#   private-ca.sh client DIR GROUP/ACCOUNT  make GROUP.ACCOUNT.crt and .key
#   private-ca.sh revoke DIR FILE.crt       revoke a certificate, and update ca.crl
#
# Making a certificate again renews it, with a new key. Certificates last two
# years, and the CA ten.
set -eu
umask 077
usage() { sed -n 's/^#   private-ca/usage: private-ca/p' "$0" >&2; exit 2; }
[ $# -ge 3 ] || usage
command=$1 dir=$2; shift 2
if [ "$command" = init ]; then mkdir "$dir" "$dir/issued"; fi
dir=$(cd "$dir" && pwd)   # in full, so that it works from anywhere
new_key() { openssl genrsa -out "$1" 2048 2>/dev/null; }
crl() { openssl ca -config "$dir/ca.cnf" -gencrl -crldays 3650 -out "$dir/ca.crl" 2>"$dir/log" || { cat "$dir/log" >&2; exit 1; }; }

# issue NAME SUBJECT EXTENSIONS
issue() {
  new_key "$dir/$1.key.new"
  openssl req -new -config "$dir/ca.cnf" -key "$dir/$1.key.new" -subj "$2" -out "$dir/csr"
  echo "$3" >"$dir/ext"
  openssl ca -config "$dir/ca.cnf" -batch -notext -days 730 -extfile "$dir/ext" -in "$dir/csr" -out "$dir/$1.crt.new" 2>"$dir/log" ||
    { cat "$dir/log" >&2; exit 1; }
  mv "$dir/$1.key.new" "$dir/$1.key"; mv "$dir/$1.crt.new" "$dir/$1.crt"
  echo "$dir/$1.crt"
}

case $command in
init)
  : >"$dir/index"
  # Go, and so Panama, insists on serial numbers of at most 20 bytes.
  openssl rand -hex 16 | sed 's/^./1/' >"$dir/serial"
  echo 01 >"$dir/crlnumber"
  cat >"$dir/ca.cnf" <<EOF
[ca]
default_ca = private
[private]
certificate = $dir/ca.crt
private_key = $dir/ca.key
database = $dir/index
serial = $dir/serial
crlnumber = $dir/crlnumber
new_certs_dir = $dir/issued
default_md = sha256
unique_subject = no
policy = any
[any]
organizationName = optional
commonName = supplied
[req]
distinguished_name = dn
[dn]
[root]
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier = hash
EOF
  new_key "$dir/ca.key"
  openssl req -x509 -new -config "$dir/ca.cnf" -extensions root -key "$dir/ca.key" -sha256 -days 3650 -subj "/CN=$1" -out "$dir/ca.crt"
  crl
  echo "$dir/ca.crt" ;;
server)
  names=
  for h in "$@"; do
    case $h in
    *:* | *[0-9].[0-9]*.[0-9]*.[0-9]*) case $h in *[!0-9a-fA-F.:]*) names="$names,DNS:$h" ;; *) names="$names,IP:$h" ;; esac ;;
    *) names="$names,DNS:$h" ;;
    esac
  done
  issue server "/CN=$1" "basicConstraints = CA:FALSE
extendedKeyUsage = serverAuth
subjectAltName = ${names#,}" ;;
client)
  case $1 in */*/* | /* | */) usage ;; */*) ;; *) usage ;; esac
  issue "${1%/*}.${1#*/}" "/O=${1%/*}/CN=${1#*/}" "basicConstraints = CA:FALSE
extendedKeyUsage = clientAuth" ;;
revoke)
  openssl ca -config "$dir/ca.cnf" -revoke "$1" 2>"$dir/log" || { cat "$dir/log" >&2; exit 1; }
  crl ;;
*) usage ;;
esac
