# Download and setup statistics

Dashboard: https://stats.davidvinu.de (GoatCounter, login with the email and password from
`~/.config/uni-vpn-stats/dashboard-password` on B250-FinTech).

## What is counted

| Path in the dashboard | Meaning |
| --- | --- |
| `/` and other pages | visits of the download page |
| `/get/uni-vpn.pkg` | Mac download |
| `/get/uni-vpn-setup.exe` | Windows download |
| `/get/uni-vpn.deb`, `/get/uni-vpn-arm64.deb` | Debian/Ubuntu download (x64, ARM) |
| `/get/uni-vpn.rpm`, `/get/uni-vpn-arm64.rpm` | Fedora download (x64, ARM) |
| `/get/uni-vpn.apk` | Android download |
| `/ping/setup/<mac\|windows\|linux\|android\|ios>` | a finished setup: the first connection that worked on a device |

GitHub's own `download_count` is no use for this: CI uploads the assets of release `latest`
again with every release, which starts the counters from zero. The apps' self-updates do not go
through `/get/`, so they are not counted as downloads.

## How it works

- `site/index.html` links the downloads to `/get/<file>`. Caddy answers with a 302 to
  `github.com/DavidVinu/uni-vpn/releases/latest/download/<file>` and `Cache-Control: no-store`
  (Cloudflare would otherwise keep the redirect of an `.exe` or `.apk` and the next downloads
  would never reach the server).
- The core (`internal/daemon/setupcount.go`) requests `https://vpn.davidvinu.de/ping/setup/<os>`
  once per device, after the first connection that worked, with the user agent
  `uni-vpn/<version> (<os>)` and nothing else. Settings' switch "Count my setup anonymously"
  (`count_setup` in config.toml, `/api/count-setup`) turns it off. The file `setup-counted` in
  the state folder marks it as sent; a failed request is tried again at the next connection.
  This covers Mac, Windows, Linux, Android and iPhone, whose apps all run the core.
- Caddy writes a JSON access log to `~/.local/share/uni-vpn-stats/access.log`.
  `uni-vpn-stats-import` (`goatcounter import -follow -format caddy`) counts each new line in
  GoatCounter. GoatCounter keeps no IP addresses and sets no cookies; it skips bots by their
  user agent (so `curl` and `wget` are not counted). `uni-vpn-stats-trim.timer` empties the log
  every day at 04:00, as the privacy page says (at most 24 hours).
- The importer reads only lines written while it runs: requests while it is stopped are not
  counted.

## Server

The files are in `packaging/site-server/`. On B250-FinTech, as super1, from a checkout:

```sh
STATS_EMAIL=<dashboard login> packaging/site-server/setup-stats.sh
```

It installs GoatCounter 2.7.0 (checksum pinned), creates the database, the login and the import
token on its first run, installs the Caddyfile, `cloudflared.yml` and the user units (old files
are kept as `.bak-<time>`), routes `stats.davidvinu.de` to tunnel `uni-vpn` and restarts the
services. Running it again is safe.

| Unit | Does |
| --- | --- |
| `uni-vpn-stats.service` | GoatCounter on `127.0.0.1:18098` (tunnel hostname `stats.davidvinu.de`) |
| `uni-vpn-stats-import.service` | feeds the access log into GoatCounter |
| `uni-vpn-stats-trim.timer` | empties the access log every day |

All are part of `uni-vpn-site.target`.
