#!/usr/bin/env bash
# Builds the Android app without Gradle. Needs a JDK, Go, the Android SDK and NDK.
#   VERSION=v0.6.0 ANDROID_HOME=... ANDROID_NDK_HOME=... android/build.sh
# Optional: KEYSTORE (PKCS12, key alias "courier") with KEYSTORE_PASS, OUT, ABIS.
set -euo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
VERSION=${VERSION:-dev}
ABIS=${ABIS:-arm64-v8a}
: "${ANDROID_HOME:?set ANDROID_HOME to the Android SDK}"
ndk=${ANDROID_NDK_HOME:-${ANDROID_NDK_LATEST_HOME:?set ANDROID_NDK_HOME to the Android NDK}}
tools=$ANDROID_HOME/build-tools/35.0.0
jar=$ANDROID_HOME/platforms/android-35/android.jar
# Relative paths given by the caller mean the caller's directory.
OUT=$(realpath -m "${OUT:-$repo/dist/Courier-android.apk}")
if [[ -n ${KEYSTORE:-} ]]; then KEYSTORE=$(realpath "$KEYSTORE"); fi

if [[ $VERSION == dev ]]; then
  code=1
elif [[ $VERSION =~ ^v?([0-9]+)\.([0-9]+)\.([0-9]+) ]]; then
  code=$((10#${BASH_REMATCH[1]} * 1000000 + 10#${BASH_REMATCH[2]} * 1000 + 10#${BASH_REMATCH[3]}))
else
  echo "VERSION must look like v1.2.3 or be dev, not '$VERSION'" >&2
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$repo"

clang_dir=$(echo "$ndk"/toolchains/llvm/prebuilt/*/bin)
for abi in $ABIS; do
  case $abi in
    arm64-v8a) goarch=arm64 triple=aarch64-linux-android30 ;;
    x86_64) goarch=amd64 triple=x86_64-linux-android30 ;;
    *) echo "unknown ABI $abi" >&2; exit 1 ;;
  esac
  echo "Building libcourier.so for $abi"
  CGO_ENABLED=1 GOOS=android GOARCH=$goarch CC="$clang_dir/$triple-clang" \
    go build -buildmode=c-shared -trimpath \
    -ldflags "-s -w -X main.version=$VERSION -extldflags=-Wl,-z,max-page-size=16384" \
    -o "$tmp/go/$abi/libcourier.so" .
  mkdir -p "$tmp/apk/lib/$abi"
  cp "$tmp/go/$abi/libcourier.so" "$tmp/apk/lib/$abi/"
done

echo "Packaging"
"$tools/aapt2" compile --dir android/res -o "$tmp/res.zip"
"$tools/aapt2" link -o "$tmp/app.apk" -I "$jar" --manifest android/AndroidManifest.xml \
  --min-sdk-version 30 --target-sdk-version 34 --version-code "$code" --version-name "${VERSION#v}" \
  --java "$tmp/gen" "$tmp/res.zip"
mkdir "$tmp/classes"
javac --release 17 -encoding utf-8 -classpath "$jar" -d "$tmp/classes" \
  $(find android/src "$tmp/gen" -name '*.java')
"$tools/d8" --release --min-api 30 --lib "$jar" --output "$tmp/apk" $(find "$tmp/classes" -name '*.class')
(cd "$tmp/apk" && zip -q "$tmp/app.apk" classes.dex && zip -q -0 -r "$tmp/app.apk" lib) # libraries stay uncompressed
"$tools/zipalign" -P 16 -f 4 "$tmp/app.apk" "$tmp/aligned.apk"

if [[ -z ${KEYSTORE:-} ]]; then
  echo "No KEYSTORE: signing with a throwaway key. This APK can't be updated by a later build."
  KEYSTORE=$tmp/throwaway.p12
  KEYSTORE_PASS=courier-android
  export KEYSTORE_PASS
  keytool -genkeypair -keystore "$KEYSTORE" -storetype PKCS12 -storepass:env KEYSTORE_PASS \
    -alias courier -keyalg RSA -keysize 2048 -validity 10000 -dname CN=Courier 2>/dev/null
fi
: "${KEYSTORE_PASS:?set KEYSTORE_PASS for KEYSTORE}"
export KEYSTORE_PASS
mkdir -p "$(dirname "$OUT")"
"$tools/apksigner" sign --ks "$KEYSTORE" --ks-key-alias courier \
  --ks-pass env:KEYSTORE_PASS --key-pass env:KEYSTORE_PASS \
  --v4-signing-enabled false --out "$OUT" "$tmp/aligned.apk"
echo "Built $OUT (versionCode $code)"
