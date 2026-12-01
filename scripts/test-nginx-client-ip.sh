#!/usr/bin/env bash
# Boots the REAL nginx config in each client-IP mode and proves, by making the
# requests, whose bucket a request lands in and what X-Forwarded-For the backend
# is handed.
#
# Why it exists: limit_req keyed on the TCP peer collapses into one bucket for
# the whole internet as soon as another proxy sits in front, and behind
# Cloudflare + Traefik that is what production did — three logins a second from
# one address answered 429 to every user. The fix (web/entrypoint-client-ip.sh)
# is a trust decision, and a trust decision has two ways to be wrong that look
# identical in the config file: too narrow (still one bucket) and too wide (a
# header picks its own bucket). Only real requests from real peers tell them
# apart, so this script gives the peers real addresses: every client below is
# its own container on a private Docker network, and nginx sees its IP.
#
# The backend is a stub server inside the same nginx that echoes the
# X-Forwarded-For it received, so "what does the Go side get" is observed on
# the wire rather than read off the config.

# SC2046: $(many N) splits into N header values on purpose.
# SC2015: `ok` always succeeds, so `a && ok || note` is an if/else.
# SC2016: nginx variable names are literal text here.
# shellcheck disable=SC2046,SC2015,SC2016
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# Digest-pinned like every CI image (CLAUDE.md §4). The same image is the
# client: it ships curl, so no second image enters the supply chain.
IMAGE=nginx:1.31-alpine@sha256:db35bfc6b2951e7f8a72db5db120288c127ffaeeb4a6d4b95a26fead017d5913
P=foldex-nginx-client-ip-$$
NET=$P-net

# Addresses the requests CLAIM. Documentation ranges for the clients; the edge
# addresses sit inside Cloudflare's published ranges.
CF_EDGE_A=172.64.1.1
CF_EDGE_B=104.16.9.9
CF_EDGE_C=162.158.4.4
CF_EDGE_D=141.101.70.1

TMP=$(mktemp -d)
cleanup() {
  local id
  for id in $(docker ps -aq --filter "name=^$P-" 2>/dev/null); do docker rm -f "$id" >/dev/null 2>&1 || true; done
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

fail=0
note() { echo "FAIL $*"; fail=1; }
ok()   { echo "ok   $*"; }

# ── Fixture: the shipped config, the shipped script, a stub backend ─────────
mkdir -p "$TMP/html" "$TMP/certs" "$TMP/conf.d"
printf '<!doctype html><title>foldex</title>\n' > "$TMP/html/index.html"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$TMP/certs/key.pem" \
  -out "$TMP/certs/cert.pem" -days 1 -subj "/CN=localhost" >/dev/null 2>&1
sed 's/__WEB_PUBLIC_HOST__/client-ip-test.invalid/g' "$ROOT/web/nginx.conf" > "$TMP/conf.d/default.conf"
# `backend` resolves to loopback (--add-host below), where this answers with
# the header it was sent. Not rate limited, so a 200 always means "nginx let
# it through" and a 429 always means "nginx's zone refused it".
cat > "$TMP/conf.d/stub-backend.conf" <<'NGINX'
server {
  listen 127.0.0.1:9089;
  location / {
    default_type text/plain;
    return 200 "xff=$http_x_forwarded_for\n";
  }
}
NGINX
cp "$ROOT/web/entrypoint-client-ip.sh" "$TMP/35-foldex-client-ip.sh"
chmod 755 "$TMP/35-foldex-client-ip.sh"
chmod -R a+rX "$TMP"

docker network create "$NET" >/dev/null
# Two client containers. `proxy` plays Traefik — the peer the operator trusts;
# `stranger` is any other machine that can reach nginx.
for c in proxy stranger; do
  docker run -d --name "$P-$c" --network "$NET" --entrypoint sleep "$IMAGE" 900 >/dev/null
done
ip_of() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"; }
PROXY_IP=$(ip_of "$P-proxy")
STRANGER_IP=$(ip_of "$P-stranger")
[[ -n $PROXY_IP && -n $STRANGER_IP && $PROXY_IP != "$STRANGER_IP" ]] || {
  echo "FAIL could not give the two clients distinct addresses ($PROXY_IP / $STRANGER_IP)"; exit 1; }

# boot <name> [docker run args...] — starts nginx the way the image does: the
# stock entrypoint runs /docker-entrypoint.d/35-foldex-client-ip.sh, which
# writes the file nginx.main.conf includes.
boot() {
  local name=$1; shift
  docker run -d --name "$P-web-$name" --network "$NET" --network-alias "$name" \
    --add-host backend:127.0.0.1 "$@" \
    -v "$ROOT/web/nginx.main.conf:/etc/nginx/nginx.conf:ro" \
    -v "$TMP/conf.d:/etc/nginx/conf.d:ro" \
    -v "$TMP/html:/usr/share/nginx/html:ro" \
    -v "$TMP/certs:/etc/nginx/certs:ro" \
    -v "$TMP/35-foldex-client-ip.sh:/docker-entrypoint.d/35-foldex-client-ip.sh:ro" \
    "$IMAGE" >/dev/null
}
wait_ready() {
  local name=$1 _
  for _ in $(seq 1 60); do
    if docker exec "$P-proxy" curl -sk -o /dev/null "https://$name:8443/" 2>/dev/null; then return 0; fi
    sleep 0.5
  done
  echo "FAIL nginx ($name) never became ready — infrastructure, not a client-IP regression"
  docker logs "$P-web-$name" 2>&1 | tail -30
  exit 1
}

# codes <client> <url> <n> [curl args...] — n requests over ONE curl process
# and one kept-alive connection, so the whole burst lands in a few
# milliseconds. Separate processes let the 2r/s bucket refill between calls,
# and a zone that does nothing would then pass as one that works.
codes() {
  local c=$1 url=$2 n=$3 i args=(); shift 3
  for ((i=0; i<n; i++)); do
    ((i)) && args+=(--next)
    args+=(-sk -o /dev/null -w '%{http_code}\n' "$@" "$url")
  done
  docker exec "$P-$c" curl "${args[@]}" 2>/dev/null || true
}
# rotating <client> <url> <header-name> [fixed curl args...] -- <value>...
# One request per value, so a bucket keyed by that header would get a fresh
# budget on every request.
rotating() {
  local c=$1 url=$2 h=$3 i=0 args=() fixed=() v; shift 3
  while [[ $1 != -- ]]; do fixed+=("$1"); shift; done; shift
  for v in "$@"; do
    ((i++)) && args+=(--next)
    args+=(-sk -o /dev/null -w '%{http_code}\n' "${fixed[@]}" -H "$h: $v" "$url")
  done
  docker exec "$P-$c" curl "${args[@]}" 2>/dev/null || true
}
count() { grep -c "^$1\$" <<<"$2" || true; }
# xff <client> <url> [curl args...] — what the backend was handed.
xff() {
  local c=$1 url=$2; shift 2
  docker exec "$P-$c" curl -sk "$@" "$url" 2>/dev/null | sed -n 's/^xff=//p'
}

# Logs are captured before grep reads them: `docker logs | grep -q` loses the
# race to SIGPIPE under pipefail and reports a present line as missing.
many() { local i; for ((i=1; i<=$1; i++)); do printf '198.51.100.%d ' "$i"; done; }

# ── Mode: OFF (no env) — must be today's behaviour, byte for byte ───────────
boot off
wait_ready off
U=https://off:8443

got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: 203.0.113.7" -H "CF-Connecting-IP: 198.51.100.1")
[[ $got == "203.0.113.7, $PROXY_IP" ]] \
  && ok "off: backend gets \$proxy_add_x_forwarded_for unchanged ('$got')" \
  || note "off: backend got X-Forwarded-For '$got', want '203.0.113.7, $PROXY_IP' — the default changed"

# Keyed on the PEER: rotating every header the client controls buys nothing.
c=$(rotating proxy "$U/api/auth/login" X-Forwarded-For -- $(many 30))
n429=$(count 429 "$c")
[[ $n429 -gt 0 ]] && ok "off: 30 logins with 30 different X-Forwarded-For from one peer -> $n429 x 429" \
  || note "off: rotating X-Forwarded-For escaped the login zone — the default trusts a header"
c=$(rotating proxy "$U/api/auth/login" CF-Connecting-IP -- $(many 10))
n429=$(count 429 "$c")
[[ $n429 -gt 0 ]] && ok "off: rotating CF-Connecting-IP from the same peer is still throttled ($n429/10 x 429)" \
  || note "off: CF-Connecting-IP picked a bucket with the feature OFF"
c=$(codes stranger "$U/api/auth/login" 5)
[[ $(count 200 "$c") -eq 5 ]] && ok "off: a different peer has its own bucket (5/5 x 200)" \
  || note "off: a different peer was throttled ($c) — buckets are not per peer"
grep -q "client IP: the TCP peer" <<<"$(docker logs "$P-web-off" 2>&1)" \
  || note "off: the entrypoint did not announce the mode"

# ── Mode: trusted proxy only ───────────────────────────────────────────────
boot proxy -e "WEB_TRUSTED_PROXY_CIDRS=$PROXY_IP/32"
wait_ready proxy
U=https://proxy:8443

got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: 6.6.6.6, 203.0.113.9")
[[ $got == "203.0.113.9" ]] && ok "proxy: backend gets the resolved client only ('$got')" \
  || note "proxy: backend got '$got', want '203.0.113.9' (rightmost hop the trusted proxy appended)"
c1=$(codes proxy "$U/api/auth/login" 30 -H "X-Forwarded-For: 203.0.113.10")
c2=$(codes proxy "$U/api/auth/login" 5  -H "X-Forwarded-For: 203.0.113.11")
[[ $(count 429 "$c1") -gt 0 && $(count 200 "$c2") -eq 5 ]] \
  && ok "proxy: two clients behind the trusted proxy get separate buckets ($(count 429 "$c1") x 429 vs 5/5 x 200)" \
  || note "proxy: clients behind the trusted proxy share a bucket (first: $(count 429 "$c1") x 429, second: $(count 200 "$c2")/5 x 200)"
got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.1")
[[ $got == "$CF_EDGE_A" ]] && ok "proxy: CF-Connecting-IP is ignored while WEB_CLOUDFLARE_CLIENT_IP is off" \
  || note "proxy: backend got '$got' — CF-Connecting-IP was believed without WEB_CLOUDFLARE_CLIENT_IP"

# ── Mode: trusted proxy + Cloudflare ─────────────────────────────────────────
boot cf -e "WEB_TRUSTED_PROXY_CIDRS=$PROXY_IP/32" -e WEB_CLOUDFLARE_CLIENT_IP=true
wait_ready cf
U=https://cf:8443

# The production shape: Traefik reports the edge, Cloudflare names the client.
got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.20")
[[ $got == "198.51.100.20" ]] && ok "cf: backend gets the Cloudflare client ('$got')" \
  || note "cf: backend got '$got', want '198.51.100.20'"
# Every proxied location, not one: each carries its own proxy_set_header.
for path in /api/x /api/auth/me /api/auth/login /api/links/1/image /go/x /n/x; do
  got=$(xff proxy "$U$path" -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.21")
  [[ $got == "198.51.100.21" ]] || note "cf: $path handed the backend '$got' — that location does not use \$fx_forwarded_for"
done
got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 2001:db8::42")
[[ $got == "2001:db8::42" ]] && ok "cf: an IPv6 CF-Connecting-IP is accepted" \
  || note "cf: IPv6 CF-Connecting-IP gave '$got'"

# Two people behind the SAME edge are two buckets.
c1=$(codes proxy "$U/api/auth/login" 30 -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.30")
c2=$(codes proxy "$U/api/auth/login" 5  -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.31")
[[ $(count 429 "$c1") -gt 0 && $(count 200 "$c2") -eq 5 ]] \
  && ok "cf: same edge, two CF-Connecting-IP -> independent buckets ($(count 429 "$c1") x 429 vs 5/5 x 200)" \
  || note "cf: same edge, two clients: first $(count 429 "$c1") x 429, second $(count 200 "$c2")/5 x 200 — want throttled vs untouched"
# ...and the same holds on the public zone (fx_public, 20r/s burst 100).
c1=$(codes proxy "$U/go/x" 160 -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.32")
c2=$(codes proxy "$U/go/x" 20  -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.33")
[[ $(count 429 "$c1") -gt 0 && $(count 200 "$c2") -eq 20 ]] \
  && ok "cf: /go/ is per client too ($(count 429 "$c1")/160 x 429 vs 20/20 x 200)" \
  || note "cf: /go/ first $(count 429 "$c1") x 429, second $(count 200 "$c2")/20 x 200"

# A CF-Connecting-IP from something that is NOT a Cloudflare edge is noise:
# rotating it per request must not buy a fresh bucket.
c=$(rotating proxy "$U/api/auth/login" CF-Connecting-IP -H "X-Forwarded-For: 203.0.113.50" -- $(many 30))
n429=$(count 429 "$c")
[[ $n429 -gt 0 ]] && ok "cf: spoofed CF-Connecting-IP behind a non-Cloudflare hop is ignored ($n429/30 x 429)" \
  || note "cf: rotating CF-Connecting-IP behind a non-Cloudflare XFF escaped the login zone"
got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: 203.0.113.50" -H "CF-Connecting-IP: 198.51.100.1")
[[ $got == "203.0.113.50" ]] || note "cf: non-Cloudflare hop + CF header handed the backend '$got', want '203.0.113.50'"

# A peer OUTSIDE the trusted CIDRs claiming to be Cloudflare: neither its
# X-Forwarded-For nor its CF-Connecting-IP may count. Rotate both.
args=()
for i in $(seq 1 30); do
  ((i>1)) && args+=(--next)
  args+=(-sk -o /dev/null -w '%{http_code}\n' -H "X-Forwarded-For: $CF_EDGE_A, 203.0.113.$i" -H "CF-Connecting-IP: 198.51.100.$i" "$U/api/auth/login")
done
c=$(docker exec "$P-stranger" curl "${args[@]}" 2>/dev/null || true)
n429=$(count 429 "$c")
[[ $n429 -gt 0 ]] && ok "cf: untrusted peer forging XFF + CF-Connecting-IP is keyed by its own address ($n429/30 x 429)" \
  || note "cf: an untrusted peer chose its own bucket with forged headers"
got=$(xff stranger "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.1")
[[ $got == "$STRANGER_IP" ]] && ok "cf: backend gets the untrusted peer's own address ('$got')" \
  || note "cf: untrusted peer handed the backend '$got', want '$STRANGER_IP'"

# Empty / garbage CF-Connecting-IP from a real edge must key by the EDGE — not
# by the empty string, which limit_req does not count at all.
for v in "" "garbage" "1..2.3" "1.2.3." "256.1.1.1" "01.2.3.4" "1.2.3.4, 5.6.7.8" "1.2.3.4 x" "::ffff:1.2.3.4" "1::2::3"; do
  if [[ -z $v ]]; then hdr=(-H "CF-Connecting-IP;"); else hdr=(-H "CF-Connecting-IP: $v"); fi
  got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_B" "${hdr[@]}")
  [[ $got == "$CF_EDGE_B" ]] || note "cf: CF-Connecting-IP '$v' handed the backend '$got', want the edge $CF_EDGE_B"
done
got=$(xff proxy "$U/api/x" -H "X-Forwarded-For: $CF_EDGE_B")
[[ $got == "$CF_EDGE_B" ]] || note "cf: absent CF-Connecting-IP handed the backend '$got', want the edge"
c=$(codes proxy "$U/api/auth/login" 30 -H "X-Forwarded-For: $CF_EDGE_C" -H "CF-Connecting-IP;")
n_empty=$(count 429 "$c")
c=$(rotating proxy "$U/api/auth/login" CF-Connecting-IP -H "X-Forwarded-For: $CF_EDGE_D" -- \
      garbage 1..2.3 256.1.1.1 01.2.3.4 "1.2.3.4, 5.6.7.8" ::ffff:1.2.3.4 1::2::3 \
      x1 x2 x3 x4 x5 x6 x7 x8 x9 x10 x11 x12 x13 x14 x15 x16 x17 x18 x19 x20 x21 x22 x23)
n_garbage=$(count 429 "$c")
[[ $n_empty -gt 0 ]] && ok "cf: empty CF-Connecting-IP does not bypass the limit ($n_empty/30 x 429)" \
  || note "cf: 30 logins with an EMPTY CF-Connecting-IP were never throttled — empty key = no limit"
[[ $n_garbage -gt 0 ]] && ok "cf: 30 garbage CF-Connecting-IP values do not bypass the limit ($n_garbage/30 x 429)" \
  || note "cf: garbage CF-Connecting-IP values each got a fresh bucket"
grep -q "Cloudflare CF-Connecting-IP: on" <<<"$(docker logs "$P-web-cf" 2>&1)" \
  || note "cf: the entrypoint did not announce the mode"

# Access log names the client, not the edge.
docker exec "$P-proxy" curl -sk -o /dev/null -H "X-Forwarded-For: $CF_EDGE_A" -H "CF-Connecting-IP: 198.51.100.77" "$U/" || true
sleep 0.3
grep -q '^198\.51\.100\.77 - ' <<<"$(docker logs "$P-web-cf" 2>&1)" \
  && ok "cf: the access log records the client, not the edge" \
  || note "cf: the access log does not start with the resolved client"

# ── Startup validation: fail CLOSED ─────────────────────────────────────────
# Each must exit non-zero with the script's message, and never serve.
refused() {
  local label=$1 name=$2 state=""; shift 2
  boot "$name" "$@"
  for _ in $(seq 1 40); do
    state=$(docker inspect -f '{{.State.Running}} {{.State.ExitCode}}' "$P-web-$name" 2>/dev/null || echo "gone")
    [[ $state == true* ]] || break
    sleep 0.25
  done
  if [[ $state == "false 0" || $state == true* ]]; then
    note "$label: container did not refuse to start (state: $state)"
  elif ! grep -q "refusing to start" <<<"$(docker logs "$P-web-$name" 2>&1)"; then
    note "$label: container exited ($state) without the script's explanation"
    docker logs "$P-web-$name" 2>&1 | tail -5
  else
    ok "$label: refused to start ($(docker logs "$P-web-$name" 2>&1 | grep -m1 '^\[foldex/web\] WEB_' | cut -c1-90)…)"
  fi
}
i=0
for bad in "10.0.0.0/33" "0.0.0.0/0" "::/0" "10.0.0.256/8" "garbage" "10.0.0.0/8,,evil" "1..2.3/8" "2001:db8::/129" ","; do
  refused "WEB_TRUSTED_PROXY_CIDRS='$bad'" "bad$((i++))" -e "WEB_TRUSTED_PROXY_CIDRS=$bad"
done
refused "WEB_CLOUDFLARE_CLIENT_IP=true without CIDRs" "bad$((i++))" -e WEB_CLOUDFLARE_CLIENT_IP=true
refused "WEB_CLOUDFLARE_CLIENT_IP=yes" "bad$((i++))" -e "WEB_TRUSTED_PROXY_CIDRS=$PROXY_IP" -e WEB_CLOUDFLARE_CLIENT_IP=yes

# ...and a validator that refuses everything would pass the block above, so the
# accepting side is asserted too: mixed separators, bare addresses, IPv6.
boot good -e "WEB_TRUSTED_PROXY_CIDRS=10.0.0.0/8, 172.16.0.0/12 192.168.0.0/16,2001:db8::/32,fd00::1,$PROXY_IP" -e WEB_CLOUDFLARE_CLIENT_IP=TRUE
wait_ready good
docker exec "$P-web-good" nginx -T 2>/dev/null | grep -q 'set_real_ip_from 2001:db8::/32;' \
  && ok "a valid mixed IPv4/IPv6 list starts and reaches set_real_ip_from" \
  || note "a valid list did not reach the running config"

# ── Source guards nginx -t cannot give ─────────────────────────────────────
if grep -n 'proxy_add_x_forwarded_for' "$ROOT/web/nginx.conf" | grep -v '^\s*[0-9]*:\s*#' | grep -q .; then
  note "web/nginx.conf uses \$proxy_add_x_forwarded_for directly — that location ignores WEB_TRUSTED_PROXY_CIDRS"
fi
while read -r key; do
  [[ $key == '$fx_client_key' ]] || note "a limit_req_zone keys on $key, not \$fx_client_key"
done < <(grep -oE '^\s*limit_req_zone\s+\S+' "$ROOT/web/nginx.main.conf" | awk '{print $2}')

[[ $fail -eq 0 ]] || exit 1
echo "client IP: peer-keyed by default; trusted proxies and Cloudflare resolve per client; forgeries and garbage stay throttled"
