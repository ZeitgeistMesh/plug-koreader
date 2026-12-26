--[[
zmsync — the loader. It never changes by "Update addon"; everything else does.

An update is put in its own folder, versions/<version>/, and one small file, "current", says which
folder to run; "previous" says which ran before it. Nothing is overwritten, so going back is a
matter of those two files, and this loader goes back BY ITSELF when the new version:
  * does not load, or fails while starting; or
  * was started twice without ever staying up for half a minute (KOReader crashed).
With no "current", the files beside this one run, as they were copied onto the reader. Copying the
folder onto the reader again also goes back to them, even when the files are the same: the folder
carries a file, "copied", which an update removes. (An update also remembers, in "base", which copied
files it was installed over, and is dropped when they are no longer those.)

A start counts against a new version only when KOReader did not then close in the ordinary way.

Should no version load at all, the menu still has an entry that goes back to those files, and
KOReader's own plugin manager can switch the plugin off.
]]

local WidgetContainer = require("ui/widget/container/widgetcontainer")
local UIManager = require("ui/uimanager")
local logger = require("logger")
local _ = require("gettext")

local ROOT = debug.getinfo(1, "S").source:sub(2):match("^(.*/)") or "./"
local MODULES = { "zmsync_core", "zmsync_vision", "zmsync_morning", "zmsync_store", "zmsync_update" }
local TRIALS = 2          -- starts a new version gets to stay up
local TRIAL_SECONDS = 30  -- how long it has to stay up

local function read(name)
    local f = io.open(ROOT .. name, "rb")
    if not f then return nil end
    local s = f:read("*a")
    f:close()
    s = s and s:match("^%s*(.-)%s*$")
    if s == "" then return nil end
    return s
end

local function write(name, text)
    local tmp = ROOT .. name .. ".new"
    local f = io.open(tmp, "wb")
    if not f then return false end
    local ok = f:write(text)
    local closed = f:close()
    if not ok or not closed then os.remove(tmp) return false end
    return os.rename(tmp, ROOT .. name) and true or false
end

-- A version is a folder name the server made: letters and digits only.
local function version(name)
    local v = read(name)
    if v and v:match("^%w+$") then return v end
    return nil
end

local function goBack(why)
    local bad, prev = version("current"), version("previous")
    logger.warn("zmsync: leaving version", bad or "(shipped)", why)
    if prev and prev ~= bad then write("current", prev) else os.remove(ROOT .. "current") end
    os.remove(ROOT .. "previous")
    os.remove(ROOT .. "trial")
    write("rejected", bad or "")
end

local basePath = package.path

-- shipped names the files that were copied onto the reader.
local function shipped()
    local parts = {}
    for _i, m in ipairs(MODULES) do parts[#parts + 1] = read(m .. ".lua") or "" end
    return require("ffi/sha2").sha256(table.concat(parts, "\0"))
end

local function load(v)
    local dir = v and (ROOT .. "versions/" .. v .. "/") or ROOT
    for _i, m in ipairs(MODULES) do package.loaded[m] = nil end
    package.path = dir .. "?.lua;" .. basePath
    local ok, class = pcall(dofile, dir .. "zmsync_core.lua")
    if not ok or type(class) ~= "table" then
        logger.warn("zmsync: could not load", dir, tostring(class))
        return nil
    end
    class.plugin_root, class.code_dir, class.code_version = ROOT, dir, v
    class.shipped_id = shipped()
    class.loader_modules = MODULES
    return class
end

local class
if read("copied") and (read("current") or read("rejected")) then
    os.remove(ROOT .. "rejected")
end
if version("current") and (read("copied") or version("base") ~= shipped()) then
    logger.warn("zmsync: the folder was copied again, so the downloaded version is dropped")
    os.remove(ROOT .. "current")
    os.remove(ROOT .. "previous")
    os.remove(ROOT .. "trial")
end
if version("current") then
    local n = tonumber(read("trial") or "")
    if n and n >= TRIALS then
        goBack("it did not stay up")
    elseif n then
        write("trial", tostring(n + 1))
        local trying, quit = version("current"), UIManager.quit
        UIManager.quit = function(self, code, ...)
            -- 1 is KOReader giving up; every other way through here was asked for.
            if code ~= 1 and version("current") == trying and tonumber(read("trial") or "") == n + 1 then
                write("trial", tostring(n))
            end
            return quit(self, code, ...)
        end
    end
end
local running = version("current")
if running then
    class = load(running)
    if not class then goBack("it does not load") running = version("current") class = running and load(running) end
end
if not class then class = load(nil) end

if class then
    local init = class.init
    class.init = function(self, ...)
        local ok, err = pcall(init, self, ...)
        if not ok then
            logger.warn("zmsync: could not start:", err)
            if class.code_version then goBack("it failed to start") end
            return
        end
        if class.code_version and read("trial") then
            UIManager:scheduleIn(TRIAL_SECONDS, function() os.remove(ROOT .. "trial") end)
        end
    end
    return class
end

-- Nothing loads: leave one way back in the menu.
local Fallback = WidgetContainer:extend{ name = "zmsync", is_doc_only = false }

function Fallback:init()
    if self.ui and self.ui.menu then self.ui.menu:registerToMainMenu(self) end
end

function Fallback:addToMainMenu(menu_items)
    menu_items.zmsync = {
        text = _("Zeitgeist (could not start)"),
        sorting_hint = "tools",
        callback = function()
            os.remove(ROOT .. "current")
            os.remove(ROOT .. "previous")
            os.remove(ROOT .. "trial")
            UIManager:askForRestart(_("Restart KOReader to run the version first installed."))
        end,
    }
end

return Fallback
