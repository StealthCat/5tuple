# Gives each program its own database account with one role. Reads password hashes only. Safe to repeat.
set -eu
umask 077
printf 'header = X-ClickHouse-User: admin\nheader = X-ClickHouse-Key: %s\n' "$(cat /run/secrets/store_admin)" > /tmp/rc
while IFS= read -r statement; do
  printf '%s' "$statement" > /tmp/statement
  wget -q -O /dev/null --config=/tmp/rc --ca-certificate=/run/secrets/store_ca --post-file=/tmp/statement https://clickhouse:8443/ 2>/dev/null ||
    { echo "provision: refused" >&2; exit 1; }
done < /run/secrets/store_users
echo "provision: ok"
