#!/usr/bin/env bash
# Sets up or updates vpn.davidvinu.de and its anonymous statistics (docs/stats.md) on
# B250-FinTech. Run as super1 from this folder of a checkout; running it again is safe.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
version=v2.7.0
sha256=98d221cb9c8ef2bf76d8daa9cca647839f8d8b0bb5bc7400ff9337c5da834511
bin="$HOME/.local/bin"
data="$HOME/.local/share/uni-vpn-stats"
stats="$HOME/.config/uni-vpn-stats"
site="$HOME/.config/uni-vpn-site"
units="$HOME/.config/systemd/user"
tunnel=c62eb343-37c2-424a-9213-91d8e1ab1349
db="sqlite+$data/goatcounter.sqlite3"
gc="$bin/goatcounter"
stamp="$(date +%Y%m%d-%H%M%S)"

mkdir -p "$bin" "$data" "$stats" "$units"
chmod 700 "$data" "$stats"

# GoatCounter, pinned.
if [ ! -x "$bin/goatcounter-$version" ]; then
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --max-time 120 -o "$tmp/gc.gz" \
    "https://github.com/arp242/goatcounter/releases/download/$version/goatcounter-$version-linux-amd64.gz"
  echo "$sha256  $tmp/gc.gz" | sha256sum -c --quiet
  gunzip -c "$tmp/gc.gz" > "$bin/goatcounter-$version"
  chmod 755 "$bin/goatcounter-$version"
fi
ln -sfn "goatcounter-$version" "$gc"

# The site and its login; the password is printed once and kept in a file only super1 reads.
if [ ! -s "$data/goatcounter.sqlite3" ]; then
  password="$(head -c 18 /dev/urandom | base64 | tr -d '/+=')"
  "$gc" db create site -createdb -db "$db" -vhost stats.davidvinu.de \
    -user.email "${STATS_EMAIL:?set STATS_EMAIL to the dashboard login}" -user.password "$password"
  (umask 077; printf '%s\n' "$password" > "$stats/dashboard-password")
  echo "Dashboard login: $STATS_EMAIL, password in $stats/dashboard-password"
fi
if [ ! -s "$stats/import.env" ]; then
  "$gc" db create apitoken -db "$db" -name import -user 1 -perm count >/dev/null
  token="$("$gc" db show apitoken -db "$db" -format json -find 1 |
    python3 -I -c 'import json, sys; print(json.load(sys.stdin)[0]["token"])')"
  (umask 077; printf 'GOATCOUNTER_API_KEY=%s\n' "$token" > "$stats/import.env")
fi

# Caddy and the tunnel: the old files stay next to the new ones.
"$bin/caddy" validate --config "$here/Caddyfile" >/dev/null
for f in Caddyfile cloudflared.yml; do
  if ! cmp -s "$here/$f" "$site/$f"; then
    cp "$site/$f" "$site/$f.bak-$stamp"
    install -m 644 "$here/$f" "$site/$f"
  fi
done
for u in uni-vpn-stats.service uni-vpn-stats-import.service uni-vpn-stats-trim.service uni-vpn-stats-trim.timer; do
  install -m 644 "$here/$u" "$units/$u"
done
if ! "$bin/cloudflared" --config "$site/cloudflared.yml" tunnel route dns "$tunnel" stats.davidvinu.de; then
  echo "DNS route not added (it may exist already)" >&2
fi

systemctl --user daemon-reload
systemctl --user enable uni-vpn-stats.service uni-vpn-stats-import.service uni-vpn-stats-trim.timer
systemctl --user restart uni-vpn-site-caddy.service
systemctl --user start uni-vpn-stats.service
systemctl --user restart uni-vpn-stats-import.service uni-vpn-site-cloudflared.service
systemctl --user start uni-vpn-stats-trim.timer

sleep 3
curl -fsS -o /dev/null -w 'site %{http_code}\n' http://127.0.0.1:18097/
curl -fsS -o /dev/null -w 'download %{http_code} -> %{redirect_url}\n' http://127.0.0.1:18097/get/uni-vpn.pkg
curl -fsS -o /dev/null -w 'dashboard %{http_code}\n' http://127.0.0.1:18098/
systemctl --user --no-pager is-active uni-vpn-site-caddy uni-vpn-site-cloudflared uni-vpn-stats uni-vpn-stats-import
