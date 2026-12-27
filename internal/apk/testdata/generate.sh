#!/bin/sh
# Regenerates the v3 index fixtures. Run from this directory with:
#   docker run --rm -v "$PWD:/out" alpine:3.23 sh /out/generate.sh
set -eu

apk add --no-cache openssl >/dev/null
work=$(mktemp -d)
cd "$work"

# A throwaway key, discarded with the container.
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out test.pem 2>/dev/null
export SOURCE_DATE_EPOCH=1704164645

mkdir x86_64 aarch64
for arch in x86_64 aarch64; do
	apk mkpkg -I name:tool -I version:1.2.3-r10 -I "arch:$arch" -I license:MIT \
		-I "description:APK v3 index fixture" -I url:https://example.com/tool \
		-I origin:tool-src -I "maintainer:Test Person <test@example.com>" \
		-I repo-commit:0123456789abcdef0123456789abcdef01234567 \
		-I build-time:1704164645 -I provider-priority:10 \
		-I "depends:busybox>=1.36 !oldtool pc:zlib~1.3 lib<2 lib2<=2 lib3>3 lib4=4 so:libtool.so.1" \
		-I "provides:cmd:tool=1.2.3-r10 tool-virtual" \
		-I "replaces:oldtool" -I "install-if:docs tool-base=1.2.3-r10" -I "recommends:tool-doc" \
		-o "$arch/tool-1.2.3-r10.apk"
	apk mkpkg -I name:libtool -I version:2.0-r0 -I "arch:$arch" -I license:MIT \
		-I "provides:so:libtool.so.1=1.0" -o "$arch/libtool-2.0-r0.apk"
done
apk mkpkg -I name:tool-doc -I version:1.2.3-r10 -I arch:noarch -I license:MIT -o x86_64/tool-doc-1.2.3-r10.apk
apk mkpkg -I name:tool -I version:1.2.3-r9 -I arch:x86_64 -I license:MIT -o x86_64/tool-1.2.3-r9.apk

# Signed, compressed and with the pkgname-spec Alpine uses.
apk mkndx --allow-untrusted --sign-key test.pem --compression deflate \
	--pkgname-spec 'x86_64/${name}-${version}.apk' -o /out/x86_64.adb x86_64/*.apk
# Unsigned, uncompressed and without a pkgname-spec.
apk mkndx --allow-untrusted --compression none -o /out/aarch64.adb aarch64/*.apk
apk adbdump /out/x86_64.adb
