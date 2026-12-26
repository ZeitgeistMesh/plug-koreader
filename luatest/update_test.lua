package.path = (os.getenv("LUATEST_DIR") or ".") .. "/?.lua;" .. package.path
local W = require("stubs")
local TMP, ADDON = os.getenv("TEST_TMP"), os.getenv("ADDON_DIR")
local ROOT = TMP .. "/plugin/"

local function read(path)
    local f = io.open(path, "rb")
    if not f then return nil end
    local s = f:read("*a")
    f:close()
    return s
end

local function install_copy()
    W.reset(os.time({ year = 2027, month = 3, day = 1, hour = 14, min = 0, sec = 0 }))
    W.path = nil
    os.execute("mkdir -p '" .. ROOT .. "' && cp '" .. ADDON .. "'/* '" .. ROOT .. "'")
end

-- the reply of GET /api/addon for a set of files, named as the server names them
local reply
local function package_of(change)
    local files = {}
    for name in pairs({ ["zmsync_core.lua"] = 1, ["zmsync_vision.lua"] = 1, ["zmsync_morning.lua"] = 1,
        ["zmsync_store.lua"] = 1, ["zmsync_update.lua"] = 1, ["ca.pem"] = 1 }) do
        files[name] = read(ADDON .. "/" .. name)
    end
    for k, v in pairs(change or {}) do files[k] = v end
    local names = {}
    for n in pairs(files) do names[#names + 1] = n end
    table.sort(names)
    local list, lines = {}, {}
    for _, n in ipairs(names) do
        list[#list + 1] = { name = n, sha256 = W.sha256(files[n]), body = files[n] }
        lines[#lines + 1] = n .. " " .. W.sha256(files[n]) .. "\n"
    end
    return { ok = true, version = W.sha256(table.concat(lines)):sub(1, 16), files = list }
end

local function boot()
    local p = W.boot({ root = ROOT })
    package.loaded["json"] = { decode = function() return reply end, encode = function() return "" end,
        util = { InitArray = function(t) return t end } }
    return p
end

local newer = function() return read(ADDON .. "/zmsync_vision.lua") .. "\n-- a newer version\n" end

local tests = {}
local function test(name, fn) tests[#tests + 1] = { name = name, fn = fn } end
local function eq(got, want, what)
    if got ~= want then error((what or "") .. ": got " .. tostring(got) .. ", want " .. tostring(want), 2) end
end

local function update(change)
    local p = boot()
    reply = package_of(change)
    local v, why = p:installAddon("x")
    return v, why, p
end

test("the running files have the version the server would give them", function()
    install_copy()
    eq(boot():installedVersion(), package_of().version)
end)

test("an update goes into its own folder and runs after a restart", function()
    install_copy()
    local shipped = read(ROOT .. "zmsync_vision.lua")
    local v, why = update({ ["zmsync_vision.lua"] = newer() })
    eq(why, nil)
    eq(read(ROOT .. "zmsync_vision.lua"), shipped, "nothing overwritten")
    local p = boot()
    eq(p.code_version, v)
    eq(p:installedVersion(), v)
    p:noteAddonVersion(v)
    eq(p:updateReady(), false)
    p:noteAddonVersion("abc123")
    eq(p:updateReady(), true)
end)

test("going back returns to the version before, and then to the copied one", function()
    install_copy()
    local v1 = update({ ["zmsync_vision.lua"] = newer() })
    W.run(1)
    local v2 = update({ ["zmsync_vision.lua"] = newer() .. "-- again\n" })
    local p = boot()
    eq(p.code_version, v2)
    p:previousVersion()
    p = boot()
    eq(p.code_version, v1)
    p:previousVersion()
    eq(boot().code_version, nil)
end)

test("a damaged, foreign or broken download changes nothing", function()
    install_copy()
    local p = boot()
    reply = package_of({ ["zmsync_vision.lua"] = newer() })
    reply.files[2].body = reply.files[2].body .. " "
    eq(p:installAddon("x"), nil, "wrong hash")
    reply = package_of({ ["zmsync_vision.lua"] = "this is not lua" })
    eq(p:installAddon("x"), nil, "does not compile")
    reply = package_of({ ["main.lua"] = "return 1" })
    eq(p:installAddon("x"), nil, "the loader is never updated")
    reply = package_of({ ["zmsync_../../x.lua"] = "return 1" })
    eq(p:installAddon("x"), nil, "a path")
    reply = package_of({ ["zmsync_vision.lua"] = newer() })
    reply.version = "0000000000000000"
    eq(p:installAddon("x"), nil, "wrong version")
    W.disk_full = true
    reply = package_of({ ["zmsync_vision.lua"] = newer() })
    eq(p:installAddon("x"), nil, "full disk")
    W.disk_full = false
    eq(read(ROOT .. "current"), nil)
    eq(boot().code_version, nil)
end)

test("a new version that will not load is left at once", function()
    install_copy()
    update({ ["zmsync_morning.lua"] = "error('boom')\n" })
    local p = boot()
    eq(p.code_version, nil)
    eq(read(ROOT .. "current"), nil)
    eq(p.morningStatus ~= nil, true, "the copied version runs")
end)

test("a new version that fails while starting is left at the next start", function()
    install_copy()
    local core = read(ADDON .. "/zmsync_core.lua"):gsub("self:morningInit%(%)", "error('boom')")
    update({ ["zmsync_core.lua"] = core })
    boot()
    eq(read(ROOT .. "current"), nil)
    eq(boot().code_version, nil)
end)

test("a new version that never stays up is left on the third start", function()
    install_copy()
    local v = update({ ["zmsync_vision.lua"] = newer() })
    eq(boot().code_version, v)
    W.tasks[#W.tasks] = nil
    eq(boot().code_version, v)
    W.tasks[#W.tasks] = nil
    eq(boot().code_version, nil)
end)

test("a new version that stayed up is kept", function()
    install_copy()
    local v = update({ ["zmsync_vision.lua"] = newer() })
    boot()
    W.run(31)
    boot()
    boot()
    eq(boot().code_version, v)
end)

test("copying the folder again drops the downloaded version, even the same files", function()
    install_copy()
    update({ ["zmsync_vision.lua"] = newer() })
    eq(boot().code_version ~= nil, true)
    os.execute("cp '" .. ADDON .. "'/* '" .. ROOT .. "'")
    eq(boot().code_version, nil)
end)

test("a version that was rolled back is not installed again", function()
    install_copy()
    local bad = { ["zmsync_morning.lua"] = "error('boom')\n" }
    local v = update(bad)
    boot()
    eq(read(ROOT .. "rejected"), v)
    local v2, why, p = update(bad)
    eq(v2, nil)
    eq(why ~= nil, true)
    p:noteAddonVersion(v)
    eq(p:updateReady(), false)
end)

test("closing KOReader quickly, twice, does not roll back a good version", function()
    install_copy()
    local v = update({ ["zmsync_vision.lua"] = newer() })
    for _ = 1, 4 do
        eq(boot().code_version, v)
        W.UI:quit()
    end
end)

test("an update without one of the plugin's files is refused", function()
    install_copy()
    local p = boot()
    reply = package_of({ ["zmsync_vision.lua"] = newer() })
    local names, lines, kept = {}, {}, {}
    for _, f in ipairs(reply.files) do
        if f.name ~= "zmsync_store.lua" then
            kept[#kept + 1] = f
            lines[#lines + 1] = f.name .. " " .. f.sha256 .. "\n"
        end
    end
    reply.files, reply.version = kept, W.sha256(table.concat(lines)):sub(1, 16)
    eq(p:installAddon("x"), nil)
end)

test("a full disk while installing the version gone back from keeps its folder", function()
    install_copy()
    local v1 = update({ ["zmsync_vision.lua"] = newer() })
    update({ ["zmsync_vision.lua"] = newer() .. "-- again\n" })
    local p = boot() -- runs the second; the first is "previous"
    reply = package_of({ ["zmsync_vision.lua"] = newer() })
    W.disk_full = true
    eq(p:installAddon("x"), nil)
    W.disk_full = false
    eq(read(ROOT .. "versions/" .. v1 .. "/zmsync_vision.lua"), newer())
end)

local failed = 0
for _, t in ipairs(tests) do
    local ok, err = pcall(t.fn)
    if not ok then
        failed = failed + 1
        print("FAIL " .. t.name .. ": " .. tostring(err))
        for _, w in ipairs(W.warnings or {}) do print("  warning: " .. w) end
    end
end
print(string.format("%d tests, %d failed", #tests, failed))
os.exit(failed == 0 and 0 or 1)
