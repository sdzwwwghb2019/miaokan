#!/usr/bin/env bash
# MeowWatch Android APK build — manual toolchain, no Gradle.
# Prereqs under ~/workspace/tools/: go, android/jdk17,
# android/sdk (platforms/android-34, build-tools/34.0.0),
# android/android-ndk-r26d, gopath/bin/gomobile.
set -euo pipefail

LITV="$(cd "$(dirname "$0")/.." && pwd)"
TOOLS="$HOME/workspace/tools"
export GOPATH="$TOOLS/gopath" GOMODCACHE="$TOOLS/gomodcache" GOCACHE="$TOOLS/gocache"
export JAVA_HOME="$TOOLS/android/jdk17"
export ANDROID_HOME="$TOOLS/android/sdk"
export ANDROID_NDK_HOME="$TOOLS/android/android-ndk-r26d"
export GOTOOLCHAIN=go1.26.12
export PATH="$TOOLS/go/bin:$TOOLS/gopath/bin:$JAVA_HOME/bin:$PATH"

BT="$ANDROID_HOME/build-tools/34.0.0"
ANDROID_JAR="$ANDROID_HOME/platforms/android-34/android.jar"
BUILD="$LITV/android/build"
# Variant: phone (default, unchanged) or tv (independent package).
# Usage: build.sh [phone|tv]   (OUT env still overrides the output)
VARIANT="${1:-${VARIANT:-phone}}"
case "$VARIANT" in
  phone)
    MANIFEST="$LITV/android/app/src/main/AndroidManifest.xml"
    OUT="${OUT:-$LITV/release/MeowWatch-android-test10.apk}"
    ;;
  tv)
    MANIFEST="$LITV/android/app/src/main/AndroidManifest-tv.xml"
    OUT="${OUT:-$LITV/release/MeowWatch-TV-v1.0.0.apk}"
    ;;
  *) echo "unknown variant: $VARIANT (phone|tv)" >&2; exit 1 ;;
esac
echo "== variant: $VARIANT ="
KEYSTORE="$LITV/android/meowwatch-release.keystore"
KEYPASS_FILE="$LITV/android/keystore.txt"

rm -rf "$BUILD"
mkdir -p "$BUILD/gen" "$BUILD/classes" "$BUILD/dex" "$BUILD/aar"

echo "== 1. copy frontend into mobile/webassets (generated) =="
rm -rf "$LITV/mobile/webassets"
cp -r "$LITV/web" "$LITV/mobile/webassets"

echo "== 2. gomobile bind (arm64, api 28) =="
(cd "$LITV/mobile" && gomobile bind -target=android/arm64 -androidapi 28 \
    -o "$BUILD/meowwatch.aar" .)
(cd "$BUILD/aar" && unzip -q -o "$BUILD/meowwatch.aar")

echo "== 3. resources: aapt2 compile + link =="
"$BT/aapt2" compile --dir "$LITV/android/app/src/main/res" -o "$BUILD/res.zip"
RES_ZIPS=("$BUILD/res.zip")
if [ "$VARIANT" = "tv" ]; then
    "$BT/aapt2" compile --dir "$LITV/android/app/src/main/res-tv" -o "$BUILD/res-tv.zip"
    RES_ZIPS+=("$BUILD/res-tv.zip")
fi
"$BT/aapt2" link -o "$BUILD/base.apk" \
    -I "$ANDROID_JAR" \
    --manifest "$MANIFEST" \
    --java "$BUILD/gen" \
    "${RES_ZIPS[@]}"

echo "== 4. javac shell =="
find "$LITV/android/app/src/main/java" "$BUILD/gen" -name '*.java' > "$BUILD/sources.txt"
javac -encoding UTF-8 -source 8 -target 8 \
    -cp "$ANDROID_JAR:$BUILD/aar/classes.jar" \
    -d "$BUILD/classes" @"$BUILD/sources.txt"

echo "== 5. d8 dex =="
# shellcheck disable=SC2046
"$BT/d8" --min-api 28 --lib "$ANDROID_JAR" --output "$BUILD/dex" \
    $(find "$BUILD/classes" -name '*.class') "$BUILD/aar/classes.jar"

echo "== 6. assemble + align =="
cp "$BUILD/base.apk" "$BUILD/unsigned.apk"
(cd "$BUILD/dex" && zip -q "$BUILD/unsigned.apk" classes.dex)
mkdir -p "$BUILD/lib/arm64-v8a"
cp "$BUILD/aar/jni/arm64-v8a/libgojni.so" "$BUILD/lib/arm64-v8a/"
(cd "$BUILD" && zip -q -0 unsigned.apk lib/arm64-v8a/libgojni.so)
"$BT/zipalign" -f 4 "$BUILD/unsigned.apk" "$BUILD/aligned.apk"

echo "== 7. sign =="
if [ ! -f "$KEYSTORE" ]; then
    PASS="$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 24)"
    keytool -genkeypair -keystore "$KEYSTORE" -alias meowwatch \
        -keyalg RSA -keysize 2048 -validity 10950 \
        -storepass "$PASS" -keypass "$PASS" \
        -dname "CN=MeowWatch, O=MeowWatch, C=CN"
    printf 'keystore: meowwatch-release.keystore\nalias: meowwatch\npassword: %s\n' "$PASS" > "$KEYPASS_FILE"
    chmod 600 "$KEYPASS_FILE" "$KEYSTORE"
    echo "generated new keystore (password in android/keystore.txt)"
fi
PASS="$(sed -n 's/^password: //p' "$KEYPASS_FILE")"
mkdir -p "$(dirname "$OUT")"
"$BT/apksigner" sign --ks "$KEYSTORE" --ks-key-alias meowwatch \
    --ks-pass "pass:$PASS" --key-pass "pass:$PASS" \
    --out "$OUT" "$BUILD/aligned.apk"

echo "== done: $OUT =="
ls -la "$OUT"
sha256sum "$OUT"
