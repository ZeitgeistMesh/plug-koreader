#!/bin/sh
# Run the plugin's Lua tests with LuaJIT.
cd "$(dirname "$0")/.." || exit 1
tmp=$(mktemp -d) || exit 1
rc=0
for f in luatest/*_test.lua; do
    TZ=UTC ADDON_DIR="$PWD/addon/zmsync.koplugin" LUATEST_DIR="$PWD/luatest" TEST_TMP="$tmp/kr" luajit "$f" || rc=1
done
rm -rf "$tmp"
exit $rc
