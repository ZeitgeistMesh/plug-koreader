package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The KOReader plugin's own tests (luatest/*_test.lua), run where LuaJIT is installed: it is
// what KOReader runs. Where it is not, this SKIPS and says so; the addon is then untested
// by this run, so look for the SKIP before trusting a green one that touched addon/.
func TestAddonLua(t *testing.T) {
	lua, err := exec.LookPath("luajit")
	if err != nil {
		t.Skip("luajit is not installed here: the addon's Lua tests did NOT run")
	}
	files, err := filepath.Glob("luatest/*_test.lua")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Lua tests found: %v", err)
	}
	addon, _ := filepath.Abs(filepath.Join("addon", addonDirName))
	dir, _ := filepath.Abs("luatest")
	for _, f := range files {
		cmd := exec.Command(lua, f)
		cmd.Env = append(os.Environ(), "TZ=UTC", "ADDON_DIR="+addon, "LUATEST_DIR="+dir, "TEST_TMP="+filepath.Join(t.TempDir(), "kr"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v\n%s", f, err, out)
		}
	}
}
