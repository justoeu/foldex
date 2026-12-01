#!/bin/sh
# foldex/web — decides which address nginx calls "the client".
#
# Runs from /docker-entrypoint.d/ before nginx starts (and once at image build,
# with no environment, to bake the default). It writes
# /etc/nginx/foldex/client-ip.conf, which nginx.main.conf includes at http
# level, and which defines the three variables every other file uses:
#
#   $fx_client_addr    the client, as text — access log, and the value below
#   $fx_client_key     the limit_req key of fx_login / fx_auth / fx_public
#                      (in the trusted modes an IPv6 client is keyed on its /64)
#   $fx_forwarded_for  the X-Forwarded-For every proxied location sends
#
# Three modes, chosen ONLY by the operator:
#
#   off (default)   the client is the TCP peer. Byte-for-byte what nginx did
#                   before these knobs existed: $binary_remote_addr keys the
#                   zones and $proxy_add_x_forwarded_for goes to the backend.
#
#   WEB_TRUSTED_PROXY_CIDRS=<cidrs>
#                   realip walks X-Forwarded-For from the right, skipping hops
#                   inside these networks. Needed whenever another proxy sits in
#                   front (Traefik, Caddy, a load balancer): without it every
#                   zone is keyed by THAT proxy and one script throttles the
#                   whole internet.
#
#   + WEB_CLOUDFLARE_CLIENT_IP=true
#                   when the address realip arrived at is a Cloudflare edge,
#                   the client is CF-Connecting-IP. Needed when the proxy in
#                   front does not trust Cloudflare and so reports the EDGE as
#                   the client — which is what Traefik does by default.
#                   SOUND ONLY when the origin accepts traffic from Cloudflare's
#                   PROXY alone (provider firewall to Cloudflare's ranges plus
#                   Authenticated Origin Pulls, or a Cloudflare Tunnel). "From
#                   Cloudflare address space" is not the same thing: a Worker's
#                   outbound fetch/raw socket also leaves from those ranges and
#                   sets whatever CF-Connecting-IP it likes.
#
# Why opt-in and not detected: whom to believe is the one decision INV-007
# keeps out of the code's hands. A guessed trust set is either too narrow
# (silent global bucket) or too wide (a spoofed header picks its own bucket and
# pins the cost on someone else's address).
#
# Fail CLOSED: an entry that does not parse refuses to start the container.
# Starting with a narrower set would be the silent global bucket again; starting
# with nginx's own lenient parse would accept 0.0.0.0/0, which trusts everyone.

# nginx variable names are literal text in this file, never shell expansions.
# shellcheck disable=SC2016
set -eu

OUT_DIR=/etc/nginx/foldex
OUT="$OUT_DIR/client-ip.conf"

die() {
  echo "[foldex/web] $*" >&2
  echo "[foldex/web] refusing to start: a wrong client-IP setting either throttles every user as one or lets a header choose its own rate-limit bucket." >&2
  exit 1
}

# Published at https://www.cloudflare.com/ips-v4 and /ips-v6 (fetched
# 2026-12-01). Cloudflare changes this list rarely and announces it; a range
# missing here only makes those edges look like ordinary clients (coarser
# buckets), it never lets anyone choose an address.
CLOUDFLARE_RANGES='
173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18
108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22
198.41.128.0/17 162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13
131.0.72.0/22
2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32
2a06:98c0::/29 2c0f:f248::/32
'

case "${WEB_CLOUDFLARE_CLIENT_IP:-false}" in
  true|TRUE|True|1)    CLOUDFLARE=1 ;;
  false|FALSE|False|0|'') CLOUDFLARE=0 ;;
  *) die "WEB_CLOUDFLARE_CLIENT_IP=${WEB_CLOUDFLARE_CLIENT_IP} is not true or false." ;;
esac

# Comma and/or whitespace separated. Each entry is an address or a CIDR, IPv4
# dotted-quad without leading zeros, or IPv6 in hex groups (no embedded IPv4,
# no zone). Strict on purpose: the same string reaches set_real_ip_from, and
# nginx itself accepts shapes (`1..2.3`, a /0) no operator means.
RAW=$(printf '%s' "${WEB_TRUSTED_PROXY_CIDRS:-}" | tr ',\t\r\n' '    ')
if ! CIDRS=$(printf '%s\n' "$RAW" | awk '
  function ipv4(a,   p, n, i) {
    n = split(a, p, ".")
    if (n != 4) return 0
    for (i = 1; i <= 4; i++)
      if (p[i] !~ /^(0|[1-9][0-9]?[0-9]?)$/ || p[i] + 0 > 255) return 0
    return 1
  }
  function groups(s, out,   g, n, i) {
    if (s == "") return 0
    n = split(s, g, ":")
    for (i = 1; i <= n; i++)
      if (g[i] !~ /^[0-9A-Fa-f][0-9A-Fa-f]?[0-9A-Fa-f]?[0-9A-Fa-f]?$/) return -1
    return n
  }
  function ipv6(a,   t, d, halves, l, r) {
    if (a !~ /^[0-9A-Fa-f:]+$/ || a ~ /:::/) return 0
    t = a
    d = gsub(/::/, "#", t)
    if (d > 1) return 0
    if (d == 0) return groups(a) == 8
    split(t, halves, "#")
    l = groups(halves[1]); r = groups(halves[2])
    return l >= 0 && r >= 0 && l + r <= 7
  }
  {
    for (i = 1; i <= NF; i++) {
      e = $i; n = split(e, part, "/")
      if (n > 2) { print "BAD " e; exit 1 }
      if (ipv4(part[1])) max = 32
      else if (ipv6(part[1])) max = 128
      else { print "BAD " e; exit 1 }
      if (n == 2) {
        # /0 is "every address on the internet is my proxy": any client could
        # then write its own X-Forwarded-For. A /1../7 (IPv4) or /1../15 (IPv6)
        # is the same mistake with extra steps — a slice of the internet no
        # proxy fleet occupies, whose every host could then pick its bucket.
        # The narrowest real cases (10.0.0.0/8; a provider /16..48 IPv6
        # allocation) stay on the right side of the floor.
        min = (max == 32) ? 8 : 16
        if (part[2] !~ /^[1-9][0-9]*$/ || part[2] + 0 > max || part[2] + 0 < min) { print "BAD " e; exit 1 }
      }
      print e
    }
  }
'); then
  die "WEB_TRUSTED_PROXY_CIDRS entry '$(printf '%s\n' "$CIDRS" | sed -n '$s/^BAD //p')' is not an IPv4/IPv6 address or a CIDR with a prefix of 8..32 / 16..128 (anything broader trusts a slice of the internet, not a proxy)."
fi

if [ -z "$CIDRS" ] && [ -n "$(printf '%s' "${WEB_TRUSTED_PROXY_CIDRS:-}" | tr -d ' \t\r\n')" ]; then
  die "WEB_TRUSTED_PROXY_CIDRS is set but names no network."
fi
if [ "$CLOUDFLARE" = 1 ] && [ -z "$CIDRS" ]; then
  die "WEB_CLOUDFLARE_CLIENT_IP=true needs WEB_TRUSTED_PROXY_CIDRS: CF-Connecting-IP is believed only when the hop the trusted proxy reports is a Cloudflare edge."
fi

render() {
  cat <<'HEAD'
# GENERATED at container start by /docker-entrypoint.d/35-foldex-client-ip.sh
# from WEB_TRUSTED_PROXY_CIDRS and WEB_CLOUDFLARE_CLIENT_IP — edits here are
# overwritten. The reasoning lives in that script and in nginx.main.conf.
HEAD

  if [ -z "$CIDRS" ]; then
    cat <<'OFF'
# Mode: off. The client is the TCP peer.
map $remote_addr                $fx_client_addr   { default $remote_addr; }
map $binary_remote_addr         $fx_client_key    { default $binary_remote_addr; }
map $proxy_add_x_forwarded_for  $fx_forwarded_for { default $proxy_add_x_forwarded_for; }
OFF
  else
    echo "# Mode: trusted proxies$( [ "$CLOUDFLARE" = 1 ] && echo ' + Cloudflare client IP' )."
    for c in $CIDRS; do echo "set_real_ip_from $c;"; done
    cat <<'PROXY'
real_ip_header    X-Forwarded-For;
real_ip_recursive on;

# The backend gets ONE hop: the client this file resolved. It trusts nginx and
# walks X-Forwarded-For from the right, so a single value is adopted as-is — and
# nothing left of it is ever reached. Forwarding the incoming chain as well
# would hand the backend client-written hops to fall back on whenever the
# resolved client happens to sit inside its own TRUSTED_PROXY_IPS.
PROXY
    if [ "$CLOUDFLARE" = 0 ]; then
      cat <<'NOCF'
map $remote_addr          $fx_client_addr   { default $remote_addr; }
map $fx_client_addr       $fx_forwarded_for { default $fx_client_addr; }
NOCF
    else
      echo
      echo '# Evaluated on the realip-resolved address: the hop the trusted proxy saw.'
      echo 'geo $remote_addr $fx_peer_is_cloudflare {'
      echo '    default 0;'
      for c in $CLOUDFLARE_RANGES; do echo "    $c 1;"; done
      echo '}'
      cat <<'CF'

# CF-Connecting-IP is a header, and a client can send one. It carries weight
# only from a Cloudflare edge, which overwrites whatever the client sent, and
# only when it is ONE syntactically valid address. Anything else — absent,
# empty, two values joined by a repeated header, `1..2.3`, a leading zero —
# keys the request by the edge instead. Never by the empty string: limit_req
# does not account an empty key, so "invalid" must not mean "unlimited".
map $http_cf_connecting_ip $fx_cf_connecting_ip_valid {
    default 0;
    "~^(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$" 1;
    "~*^(?:(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}|(?:[0-9a-f]{1,4}:){1,7}:|(?:[0-9a-f]{1,4}:){1,6}:[0-9a-f]{1,4}|(?:[0-9a-f]{1,4}:){1,5}(?::[0-9a-f]{1,4}){1,2}|(?:[0-9a-f]{1,4}:){1,4}(?::[0-9a-f]{1,4}){1,3}|(?:[0-9a-f]{1,4}:){1,3}(?::[0-9a-f]{1,4}){1,4}|(?:[0-9a-f]{1,4}:){1,2}(?::[0-9a-f]{1,4}){1,5}|[0-9a-f]{1,4}:(?::[0-9a-f]{1,4}){1,6}|:(?:(?::[0-9a-f]{1,4}){1,7}|:))$" 1;
}

map "$fx_peer_is_cloudflare$fx_cf_connecting_ip_valid" $fx_client_addr {
    default $remote_addr;
    11      $http_cf_connecting_ip;
}
map $fx_client_addr $fx_forwarded_for { default $fx_client_addr; }
CF
    fi
    cat <<'KEY'

# The rate-limit key: an IPv4 client is its address; an IPv6 client is its /64.
# One subscriber line, one VPS or one cloud instance normally holds a whole
# /64, so keying on the /128 would hand its owner 2^64 fresh buckets — the
# zones would exist for IPv4 and only look like they exist for IPv6.
#
# nginx has no address arithmetic, so the /64 is cut from the TEXT, and the
# text has many spellings of one address: `::` may stand for one to eight zero
# groups, anywhere. Each branch below fixes how many groups sit left (l) and
# right (r) of the `::`, which fixes how many zeros it hides and therefore
# what the first four groups are; `0{0,3}` drops leading zeros. First match
# wins, so the exact-r branches precede the catch-all of each l. Only
# hex-and-colon strings reach a branch: `::ffff:1.2.3.4` and every IPv4 key by
# their full text (default). The input is either nginx's own spelling of a
# socket address (canonical) or a CF-Connecting-IP already validated above;
# hex CASE is not folded, which matters only if a client could write that
# header — and then it could pick any address anyway.
#
# Text for every branch, not $binary_remote_addr: one zone holding binary keys
# and textual ones could, in principle, let a 16-byte IPv6 address collide
# with someone's 16-character string.
map $fx_client_addr $fx_client_key {
    default $fx_client_addr;
    "~*^0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4}):[0-9a-f:]*$" "$1:$2:$3:$4::/64";
    "~*^0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})::[0-9a-f:]*$"                    "$1:$2:$3:0::/64";
    "~*^0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})::0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"           "$1:$2:0:$3::/64";
    "~*^0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})::[0-9a-f:]*$"                                           "$1:$2:0:0::/64";
    "~*^0{0,3}([0-9a-f]{1,4})::0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"           "$1:0:$2:$3::/64";
    "~*^0{0,3}([0-9a-f]{1,4})::0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"                                 "$1:0:0:$2::/64";
    "~*^0{0,3}([0-9a-f]{1,4})::[0-9a-f:]*$"                                                                 "$1:0:0:0::/64";
    "~*^::0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"          "0:$1:$2:$3::/64";
    "~*^::0{0,3}([0-9a-f]{1,4}):0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"                                "0:0:$1:$2::/64";
    "~*^::0{0,3}([0-9a-f]{1,4})(?::[0-9a-f]{1,4}){4}$"                                                      "0:0:0:$1::/64";
    "~*^::[0-9a-f:]*$"                                                                                      "0:0:0:0::/64";
}
KEY
  fi
}

# Written only when it differs from what is there. The image bakes the
# default at build time, so a container started with no env on a read-only
# root filesystem (or with this directory not writable) finds the file it
# would write already in place and starts. Any OTHER mode on such a root
# cannot apply and refuses: running with the baked default instead would be
# the silent global bucket this script exists to prevent.
CONTENT=$(render)
if [ -f "$OUT" ] && [ "$(cat "$OUT")" = "$CONTENT" ]; then
  :
else
  TMP="$OUT.tmp.$$"
  if ! { mkdir -p "$OUT_DIR" && printf '%s\n' "$CONTENT" > "$TMP" && mv -f "$TMP" "$OUT"; } 2>/dev/null; then
    rm -f "$TMP" 2>/dev/null || true
    echo "[foldex/web] cannot write $OUT (read-only filesystem?)." >&2
    echo "[foldex/web] refusing to start: the client-IP mode asked for differs from the one baked into the image, and nginx would otherwise run with the wrong one." >&2
    exit 1
  fi
fi

if [ -z "$CIDRS" ]; then
  echo "[foldex/web] client IP: the TCP peer (WEB_TRUSTED_PROXY_CIDRS unset)"
else
  echo "[foldex/web] client IP: X-Forwarded-For believed from $(printf '%s' "$CIDRS" | tr '\n' ','); Cloudflare CF-Connecting-IP: $( [ "$CLOUDFLARE" = 1 ] && echo on || echo off)"
fi
