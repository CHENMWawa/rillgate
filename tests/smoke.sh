#!/bin/bash
# Uses disposable credentials and loopback only. Supply paths, not a live state directory.
set -euo pipefail
umask 077
: "${RG:?set RG to the native rillgate executable}" "${XRAY:?set XRAY to the native Xray executable}"
d=$(mktemp -d); pids=()
finish(){ for pid in "${pids[@]}";do kill "$pid" 2>/dev/null || :;wait "$pid" 2>/dev/null || :;done; rm -rf "$d"; }
trap finish EXIT
mkdir -p "$d/tls" "$d/client/rules"
cat >"$d/node.json" <<'JSON'
{"host":"127.0.0.1","listen":"127.0.0.1","port":34443,"subscription_port":34444,"stats_port":34445,"timezone":"UTC"}
JSON
openssl req -new -x509 -nodes -newkey ec -pkeyopt ec_paramgen_curve:P-256 -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 -days 1 -keyout "$d/tls/privkey.pem" -out "$d/tls/fullchain.pem" 2>/dev/null
rg(){ "$RG" -offline -xray "$XRAY" -config "$d/node.json" -state "$d/state" -tls-dir "$d/tls" "$@"; }
rg sync
"$XRAY" run -test -c "$d/state/core/config.json"
rg user add test1 1048576
rg user add test2 0
rg user list
"$XRAY" run -test -c "$d/state/core/config.json"
"$XRAY" run -c "$d/state/core/config.json" >"$d/xray.log" 2>&1 & pids+=("$!")
"$RG" -config "$d/node.json" -state "$d/state" -tls-dir "$d/tls" serve >"$d/feed.log" 2>&1 & pids+=("$!")
sleep 1; for pid in "${pids[@]}"; do kill -0 "$pid" || { cat "$d"/*.log; exit 1; };done
"$XRAY" api statsquery --server=127.0.0.1:34445 -pattern 'user>>>' >"$d/stats.json"
fetch(){ curl -fsS --max-time 5 --noproxy '*' --cacert "$d/tls/fullchain.pem" -D "$d/headers" -o "$2" "$1"; }
url=$(rg link test1 mihomo); fetch "$url" "$d/client/config.yaml"; grep -iq 'subscription-userinfo: .*total=1048576' "$d/headers";grep -q 'xtls-rprx-vision' "$d/client/config.yaml"
fetch "$(rg link test1 sub)" "$d/raw"; base64 -d "$d/raw" | grep -q '^vless://';echo 'HTTPS, headers and formats OK'
if [ -n "${MIHOMO:-}" ];then
 : "${RULES:?set RULES to the directory with geosite.mrs and geoip.mrs}"
 cp "$RULES/geosite.mrs" "$d/client/rules/rillgate-domain.mrs"; cp "$RULES/geoip.mrs" "$d/client/rules/rillgate-ip.mrs"
 "$MIHOMO" -t -d "$d/client" -f "$d/client/config.yaml"
fi
rg user rotate-token test1
test "$(curl -sS --max-time 5 --noproxy '*' --cacert "$d/tls/fullchain.pem" -o /dev/null -w '%{http_code}' "$url")" = 404
fetch "$(rg link test1 mihomo)" "$d/new"; cmp "$d/new" "$d/client/config.yaml";echo 'token rotation OK'
# No certificate at the feed listener. The node config and TLS policy stay identical.
sed 's/"subscription_port":34444/"subscription_port":34446,"subscription_scheme":"http","subscription_listen":"127.0.0.1"/' "$d/node.json" >"$d/http.json"
plain(){ "$RG" -offline -xray "$XRAY" -config "$d/http.json" -state "$d/state" -tls-dir "$d/missing" "$@"; }
"$RG" -config "$d/http.json" -state "$d/state" -tls-dir "$d/missing" serve >"$d/plain.log" 2>&1 & pids+=("$!")
sleep 1
url=$(plain link test1); [[ $url = http://127.0.0.1:34446/mihomo/* ]]
curl -fsS --noproxy '*' --max-time 5 -o "$d/plain" "$url"; cmp "$d/plain" "$d/client/config.yaml"
sed 's/34444/34447/' "$d/node.json" >"$d/secure.json"
if timeout 3 "$RG" -config "$d/secure.json" -state "$d/state" -tls-dir "$d/missing" serve >"$d/missing.log" 2>&1;then exit 1;else test "$?" = 1;fi
grep -q 'fullchain.pem' "$d/missing.log"
echo 'HTTP without certificate and HTTPS fail-closed OK'

# Re-publish two routes to the same identity. Exercise both formats over
# the original HTTPS URL without starting an extra inbound.
sed 's/^{/{"outbound_strategy":"ipv4_only",/' "$d/node.json" >"$d/v4.json"
sed 's/^{/{"endpoints":[{"name":"Rillgate","host":"127.0.0.1","port":34443},{"name":"Rillgate IPv6","host":"::1","port":34443,"tls_server_name":"127.0.0.1"}],/' "$d/v4.json" >"$d/dual.json"
publish(){ "$RG" -offline -xray "$XRAY" -config "$1" -state "$d/state" -tls-dir "$d/tls" sync; }
publish "$d/v4.json"; cp "$d/state/core/config.json" "$d/prior"
url=$(rg link test1); publish "$d/dual.json"; cmp "$d/prior" "$d/state/core/config.json"
fetch "$url" "$d/client/dual.yaml"; grep -q 'MATCH,Rillgate-Select' "$d/client/dual.yaml"
test "$(grep -c 'servername: "127.0.0.1"' "$d/client/dual.yaml")" = 2
fetch "$(rg link test1 sub)" "$d/both"; base64 -d "$d/both" >"$d/uris"
test "$(grep -c '^vless://' "$d/uris")" = 2; grep -q '@\[::1\]:34443?.*sni=127.0.0.1' "$d/uris"
if [ -n "${MIHOMO:-}" ];then "$MIHOMO" -t -d "$d/client" -f "$d/client/dual.yaml";fi
publish "$d/node.json"; fetch "$url" "$d/restored"; cmp "$d/restored" "$d/client/config.yaml"
echo 'dual publication, core equivalence and legacy restore OK'
