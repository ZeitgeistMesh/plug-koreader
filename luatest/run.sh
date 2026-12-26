#!/bin/sh
# Run the plugin's Lua tests with LuaJIT. When they all pass, luatest/passed.sha256 records WHICH
# files passed: the build's sandbox has no LuaJIT, and the Go test there accepts only those files.
cd "$(dirname "$0")/.." || exit 1
tmp=$(mktemp -d) || exit 1
rc=0
for f in luatest/*_test.lua; do
    TZ=UTC ADDON_DIR="$PWD/addon/zmsync.koplugin" LUATEST_DIR="$PWD/luatest" TEST_TMP="$tmp/kr" luajit "$f" || rc=1
done
rm -rf "$tmp"
if [ $rc -eq 0 ]; then
    for f in $(ls addon/zmsync.koplugin/* luatest/*.lua | LC_ALL=C sort); do
        echo "$f $(sha256sum < "$f" | cut -d' ' -f1)"
    done | sha256sum | cut -d' ' -f1 > luatest/passed.sha256
fi
exit $rc
