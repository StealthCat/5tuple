# Checks the settings before anything else starts. Messages name a setting and never repeat its value.
set -eu
bad() { echo "preflight: $1" >&2; exit 1; }
matches() { printf '%s' "$1" | grep -Eqx "$2" && [ "$(printf '%s' "$1" | wc -l)" -eq 0 ]; }

byte='(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])'
private="(127\.$byte|10\.$byte|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.$byte\.$byte"
matches "$UI_BIND" "$private" || bad "FLOWWATCH_UI_BIND must be one private or loopback IPv4 address"
matches "$UI_PORT" '[1-9][0-9]{0,4}' && [ "$UI_PORT" -le 65535 ] || bad "FLOWWATCH_UI_PORT must be 1 to 65535"
matches "$SOURCE" '[0-9a-f]{32}' || bad "FLOWWATCH_SOURCE must be 32 lowercase hex digits"
matches "$ORIGIN" 'https://[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[1-9][0-9]{0,4})?' || bad "FLOWWATCH_ORIGIN must look like https://name or https://name:port"
case "$ORIGIN" in
  *:443) bad "FLOWWATCH_ORIGIN must leave out :443, as browsers do" ;;
  https://*:*) [ "${ORIGIN##*:}" = "$UI_PORT" ] ;;
  *) [ "$UI_PORT" = 443 ] ;;
esac || bad "the ports in FLOWWATCH_ORIGIN and FLOWWATCH_UI_PORT differ"
matches "$RETAIN" '[1-9][0-9]{0,2}h' && [ "${RETAIN%h}" -le 720 ] || bad "FLOWWATCH_SUMMARY_RETENTION must be 1h to 720h"

if [ -n "${DETAIL:-}" ]; then
  [ "$OUTPUT" = on ] && [ "$STORAGE" = on ] || bad "detail needs FLOWWATCH_FLOW_OUTPUT=on and FLOWWATCH_DETAIL_STORAGE=on"
  days() { matches "$2" '[1-9][0-9]?' && [ "$2" -ge 3 ] && [ "$2" -le 30 ] || bad "$1 must be 3 to 30"; }
  matches "$RAW" '[1-9][0-9]?' && [ "$RAW" -ge 2 ] && [ "$RAW" -le 24 ] || bad "FLOWWATCH_RAW_HOURS must be 2 to 24"
  days FLOWWATCH_HOURLY_DAYS "$HOURLY"
  days FLOWWATCH_DAILY_DAYS "$DAILY"
fi
echo "preflight: ok"
