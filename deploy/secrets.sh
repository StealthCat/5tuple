#!/bin/sh
# Makes the certificates and passwords of the private stack. Existing ones are never replaced.
#   sudo ./secrets.sh summary DIR NAME_OR_IP    everything compose.yaml needs
#   sudo ./secrets.sh detail DIR                what compose.detail.yaml needs in addition
# Root is needed because Compose keeps the owner of each file, and each belongs to one service.
# To renew a certificate, move its three files (ca, cert, key) away, run this again, then
# `docker compose up -d --force-recreate`. The same works for a password.
set -eu
fail() { echo "secrets.sh: $1" >&2; exit 1; }
[ $# -ge 2 ] || fail "usage: secrets.sh summary DIR NAME_OR_IP | secrets.sh detail DIR"
mode=$1 dir=$2
[ "$(id -u)" = 0 ] || fail "run this as root"
case "$dir" in /*) ;; *) fail "DIR must be an absolute path" ;; esac
umask 077
[ -d "$dir" ] || mkdir "$dir"
[ ! -L "$dir" ] && [ "$(stat -c '%u %a' "$dir")" = "0 700" ] || fail "DIR must belong to root with mode 0700"
cd "$dir"
work=$(mktemp -d "$dir/.new.XXXXXX")
trap 'rm -rf "$work"' EXIT

put() { # put NAME OWNER
  chown "$2:$2" "$work/$1"
  chmod 0400 "$work/$1"
  mv -n "$work/$1" "$dir/$1"
}
certificate() { # certificate NAME OWNER SUBJECT_ALT_NAMES: a CA that signs one certificate, and then loses its key
  [ -e "$1_cert" ] && return
  [ ! -e "$1_ca" ] && [ ! -e "$1_key" ] || fail "$1_ca or $1_key exists without $1_cert"
  curve="-newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes"
  printf '[req]\ndistinguished_name=dn\n[dn]\n[ca]\nbasicConstraints=critical,CA:true,pathlen:0\nkeyUsage=critical,keyCertSign\nsubjectKeyIdentifier=hash\n[leaf]\nbasicConstraints=critical,CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=%s\n' "$3" > "$work/conf"
  openssl req -x509 $curve -config "$work/conf" -extensions ca -keyout "$work/ca_key" -out "$work/$1_ca" -days 397 -subj "/CN=private $1 CA" 2>/dev/null
  openssl req $curve -config "$work/conf" -keyout "$work/$1_key" -out "$work/csr" -subj "/CN=$1" 2>/dev/null
  openssl x509 -req -in "$work/csr" -CA "$work/$1_ca" -CAkey "$work/ca_key" -set_serial "0x$(openssl rand -hex 16)" -days 397 -extfile "$work/conf" -extensions leaf -out "$work/$1_cert" 2>/dev/null
  rm -f "$work/ca_key" "$work/csr" "$work/conf"
  put "$1_cert" "$2"
  put "$1_key" "$2"
  chmod 0444 "$work/$1_ca" # public
  mv -n "$work/$1_ca" "$dir/$1_ca"
}
password() { # password NAME OWNER
  [ -e "$1" ] && return
  openssl rand -hex 32 > "$work/$1"
  put "$1" "$2"
}
derived() { # derived NAME OWNER: made from other files, so it is replaced if they changed
  cmp -s "$work/$1" "$1" && return
  rm -f "$1"
  put "$1" "$2"
}
hash() { tr -d '\n' < "$1" | sha256sum | cut -d' ' -f1; }

case "$mode" in
summary)
  [ $# = 3 ] || fail "summary needs the name or address that people open"
  case "$3" in
  *[!0-9.]*) case "$3" in *[!a-z0-9.-]* | -* | .*) fail "NAME_OR_IP has characters that cannot be used" ;; esac; names="DNS:$3" ;;
  *) names="IP:$3" ;;
  esac
  certificate ui 65530 "$names"
  certificate api 65531 "DNS:api"
  ;;
detail)
  [ $# = 2 ] || fail "detail takes no name"
  certificate store 101 "DNS:clickhouse,DNS:localhost"
  password store_admin 65533
  password store_writer 65533
  password store_maintenance 65533
  password store_policy 65533
  password store_read_flows 65531
  # The database gets hashes only.
  printf '<clickhouse><users><default remove="1"/><admin><password_sha256_hex>%s</password_sha256_hex><networks><ip>::/0</ip></networks><profile>default</profile><quota>default</quota><access_management>1</access_management></admin></users></clickhouse>\n' "$(hash store_admin)" > "$work/store_admin_hash.xml"
  for role in writer maintenance policy read_flows; do
    h=$(hash "store_$role")
    printf "CREATE USER IF NOT EXISTS fw_$role IDENTIFIED WITH sha256_hash BY '$h'\nALTER USER fw_$role IDENTIFIED WITH sha256_hash BY '$h'\nGRANT flowwatch_$role TO fw_$role\n"
  done > "$work/store_users.sql"
  derived store_admin_hash.xml 101
  derived store_users.sql 65533
  ;;
*) fail "the first word must be summary or detail" ;;
esac
echo "done: $mode"
