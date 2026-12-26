package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// luaStamp names the exact addon and test files, as luatest/run.sh does.
func luaStamp(t *testing.T) string {
	t.Helper()
	var files []string
	for _, pattern := range []string{"addon/" + addonDirName + "/*", "luatest/*.lua"} {
		m, err := filepath.Glob(pattern)
		if err != nil || len(m) == 0 {
			t.Fatalf("nothing matches %s: %v", pattern, err)
		}
		files = append(files, m...)
	}
	slices.Sort(files)
	var lines strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines.WriteString(f + " " + sum(b) + "\n")
	}
	return sum([]byte(lines.String()))
}

// The KOReader plugin's own tests (luatest/*_test.lua). LuaJIT is what KOReader runs; where it is
// installed they run here. Where it is not (the build's sandbox), a skip would read as "ok", so
// this FAILS unless luatest/run.sh has passed on exactly these files and recorded it.
func TestAddonLua(t *testing.T) {
	want := luaStamp(t)
	recorded, _ := os.ReadFile("luatest/passed.sha256")
	current := strings.TrimSpace(string(recorded)) == want
	if _, err := exec.LookPath("luajit"); err != nil {
		if !current {
			t.Fatal("the addon or its Lua tests changed and have not passed anywhere: run luatest/run.sh where LuaJIT is installed and commit luatest/passed.sha256")
		}
		t.Log("LuaJIT is not installed here; luatest/run.sh passed on exactly these files")
		return
	}
	out, err := exec.Command("sh", "luatest/run.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !current {
		t.Error("luatest/passed.sha256 was out of date and has been rewritten: commit it, or the build will refuse")
	}
}
