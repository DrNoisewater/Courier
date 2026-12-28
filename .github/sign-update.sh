#!/usr/bin/env bash
# Writes update.json, the list Courier checks for updates, and its signature.
#   KEYSTORE_PASS=... .github/sign-update.sh v0.6.0 dist courier.p12
set -euo pipefail
version=$1 dist=$2 keystore=$3
here=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

entry() {
  jq -n --arg platform "$1" --arg name "$2" --arg sum "$(sha256sum "$dist/$2" | cut -d' ' -f1)" \
    --argjson size "$(stat -c %s "$dist/$2")" '{($platform): {name: $name, sha256: $sum, size: $size}}'
}
{
  entry windows-amd64 Courier-windows-x64.exe
  entry darwin-arm64 Courier-mac-arm64
  entry linux-amd64 Courier-linux-x64
  entry android-arm64 Courier-android.apk
} | jq -s --arg version "$version" '{version: $version, files: add}' > "$dist/update.json"

openssl pkcs12 -in "$keystore" -nocerts -nodes -passin env:KEYSTORE_PASS |
  openssl dgst -sha256 -sign /dev/stdin -out "$dist/update.json.sig" "$dist/update.json"

# Every installed Courier will check against this key. The wrong one must stop the release, not the updates.
sed -n 's/^\tupdateKey = "\(.*\)"$/\1/p' "$here/update.go" | base64 -d > "$dist/key.der"
trap 'rm -f "$dist/key.der"' EXIT
openssl dgst -sha256 -verify "$dist/key.der" -keyform DER -signature "$dist/update.json.sig" "$dist/update.json"
