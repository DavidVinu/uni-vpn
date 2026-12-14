#!/usr/bin/env bash
# openconnect.exe for Windows with every DLL it loads and Wintun, into OUT-DIR, and their
# licences into OUT-DIR/licenses.
# OpenConnect-GUI's installer has no openconnect.exe and neither MSYS2 nor Fedora package one,
# so uni-vpn cross-builds the release the way OpenConnect's own Windows CI does.
# Runs in a Fedora container (see ci.yml).
# Usage: packaging/windows/build-openconnect.sh OUT-DIR
set -euo pipefail
out=$(realpath -m "$1")
repo=$(cd "$(dirname "$0")/../.." && pwd)
version=9.21
# The release, signed by David Woodhouse (BE07D9FD54809AB2C4B0FF5F63762CDA67E2F359).
sha256=5b32369467db6e5f317aa1ed12cfcbb81ed00bdbc765450b6bfcbdc300944a58
root=/usr/x86_64-w64-mingw32/sys-root/mingw
dnf install -y -q make gcc patch pkgconf-pkg-config gettext unzip mingw64-gcc mingw64-binutils \
  mingw64-gnutls mingw64-libxml2 mingw64-zlib mingw64-gettext >/dev/null
work=$(mktemp -d)
curl -fsSL --retry 5 --retry-all-errors --retry-delay 15 -o "$work/src.tar.gz" "https://www.infradead.org/openconnect/download/openconnect-$version.tar.gz"
echo "$sha256  $work/src.tar.gz" | sha256sum -c -
tar -xzf "$work/src.tar.gz" -C "$work"
cd "$work/openconnect-$version"
# A message-mode pipe as tun handle, for the core's in-process tunnel (internal/libtunnel).
patch -p1 < "$repo/packaging/windows/openconnect-pipe-tun.patch"
# What the program's --authgroup and --no-external-auth set, for the in-process tunnel: the
# same addition as packaging/ios/build-native.sh, exported from the DLL (libopenconnect.map).
# internal/octunnel/shim.c calls it.
cat >>library.c <<'EOF'

void uni_vpn_set_login(struct openconnect_info *vpninfo, const char *authgroup, int no_external_auth)
{
	free(vpninfo->authgroup);
	vpninfo->authgroup = authgroup && *authgroup ? strdup(authgroup) : NULL;
	vpninfo->no_external_auth = no_external_auth;
}
EOF
grep -q '^	openconnect_read_file;$' libopenconnect.map.in
sed -i 's/^	openconnect_read_file;$/&\n	uni_vpn_set_login;/' libopenconnect.map.in
# uni-vpn passes its own script; this default is never used.
mingw64-configure --disable-nls --without-libpskc --without-stoken --without-libproxy \
  --with-vpnc-script=vpnc-script-win.js >/dev/null
touch vpnc-script-win.js  # else make downloads the latest one
make -s -j"$(nproc)" >/dev/null
# Headers, import library and pkg-config file into the MinGW root, for a core built with cgo
# (build-core-inprocess.sh).
make -s install >/dev/null
mkdir -p "$out/licenses"
cp .libs/openconnect.exe .libs/libopenconnect-5.dll "$out/"
cp COPYING.LGPL "$out/licenses/openconnect-COPYING.LGPL"
cp json/LICENSE "$out/licenses/openconnect-json-parser-LICENSE"
# The DLLs it loads, and theirs, from Fedora; Windows' own ones are not in $root/bin and stay out.
todo=("$out/openconnect.exe" "$out/libopenconnect-5.dll")
while ((${#todo[@]})); do
  file="${todo[0]}"
  todo=("${todo[@]:1}")
  for dll in $(x86_64-w64-mingw32-objdump -p "$file" | awk '/DLL Name:/ { print $3 }'); do
    src=$(find "$root/bin" -maxdepth 1 -iname "$dll" | head -n1)
    if [[ -n "$src" && ! -e "$out/$(basename "$src")" ]]; then
      cp "$src" "$out/"
      todo+=("$out/$(basename "$src")")
      # The licence files of the Fedora package it comes from.
      package=$(rpm -qf --qf '%{NAME}\n' "$src" | head -n1)
      for file in $(rpm -qL "$package"); do
        if [ -f "$file" ]; then cp "$file" "$out/licenses/$package-$(basename "$file")"; fi
      done
    fi
  done
done
# Wintun, signed by WireGuard LLC, checked against the SHA-256 of the release.
curl -fsSL --retry 5 --retry-all-errors --retry-delay 15 -o "$work/wintun.zip" https://www.wintun.net/builds/wintun-0.14.1.zip
echo "07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51  $work/wintun.zip" | sha256sum -c -
unzip -o -j -q "$work/wintun.zip" wintun/bin/amd64/wintun.dll -d "$out"
unzip -p "$work/wintun.zip" wintun/LICENSE.txt >"$out/licenses/wintun-LICENSE.txt"
ls -l "$out" "$out/licenses"
