-- stubs.lua — enough of KOReader for the plugin's own code to run unchanged, on a clock the
-- tests move by hand. Files are real files in a scratch directory, so what survives a "reboot"
-- is what was actually written.

local W = {}
local ADDON = assert(os.getenv("ADDON_DIR"), "ADDON_DIR")
local TMP = assert(os.getenv("TEST_TMP"), "TEST_TMP")
package.path = ADDON .. "/?.lua;" .. package.path

local realTime, realDate, realOpen = os.time, os.date, io.open
os.time = function(t)
    if t then return realTime(t) end
    return W.clock
end
os.date = function(fmt, t) return realDate(fmt, t or W.clock) end
io.open = function(path, mode)
    local f, err = realOpen(path, mode)
    if f and W.disk_full and mode == "wb" then
        -- the disk takes the first bytes and no more
        return { write = function(_, s) f:write(s:sub(1, 5)) return nil, "No space left on device" end,
                 flush = function() return true end, close = function() return f:close() end }
    end
    return f, err
end

local function sh(cmd)
    local p = assert(io.popen(cmd))
    local out = p:read("*a")
    p:close()
    return out
end

local function sha256(s)
    local path = TMP .. ".hash"
    local f = assert(realOpen(path, "wb"))
    f:write(s)
    f:close()
    return sh("sha256sum '" .. path .. "'"):match("^%x+")
end
W.sha256 = sha256

local function serialize(v)
    local t = type(v)
    if t == "string" then return string.format("%q", v) end
    if t ~= "table" then return tostring(v) end
    local parts = {}
    for k, x in pairs(v) do
        if type(x) ~= "function" then parts[#parts + 1] = "[" .. serialize(k) .. "]=" .. serialize(x) end
    end
    return "{" .. table.concat(parts, ",") .. "}"
end

-- a widget of any kind: it keeps what it was given
local function widgetClass(kind)
    local c = {}
    function c:new(o)
        o = o or {}
        o.kind = o.kind or kind
        o.getSize = o.getSize or function() return { w = 100, h = 40 } end
        o.getHeight = o.getHeight or function() return 60 end
        return o
    end
    return c
end

local function baseClass()
    local C = {}
    C.__index = C
    function C:extend(o)
        o = o or {}
        o.__index = o
        o.extend, o.new = C.extend, C.new
        return setmetatable(o, self)
    end
    function C:new(o)
        o = setmetatable(o or {}, self)
        if o.init then o:init() end
        return o
    end
    return C
end

local function settingsObject(file, data)
    local s = { file = file, data = data }
    function s:readSetting(k, d) if self.data[k] == nil then return d end return self.data[k] end
    function s:saveSetting(k, v) self.data[k] = v return self end
    function s:delSetting(k) self.data[k] = nil return self end
    function s:has(k) return self.data[k] ~= nil end
    function s:isTrue(k) return self.data[k] == true end
    function s:makeTrue(k) self.data[k] = true end
    function s:makeFalse(k) self.data[k] = false end
    function s:flush() if self.on_flush then self.on_flush() end end
    return s
end

local function install()
    local ui_stack, tasks, hooks = {}, {}, {}
    local UIManager = { prevented = 0, suspends = 0 }
    function UIManager:scheduleIn(d, fn) tasks[#tasks + 1] = { at = W.clock + d, fn = fn } end
    function UIManager:nextTick(fn) self:scheduleIn(0, fn) end
    function UIManager:unschedule(fn)
        for i = #tasks, 1, -1 do if tasks[i].fn == fn then table.remove(tasks, i) end end
    end
    -- as KOReader's: closing frees what a widget drew with, so showing it again without building
    -- it anew would crash the reader
    function UIManager:show(w)
        assert(not (w[1] and w[1].freed), "a closed widget was shown again without being rebuilt")
        ui_stack[#ui_stack + 1] = w
    end
    function UIManager:close(w)
        if w[1] then w[1].freed = true end
        for i = #ui_stack, 1, -1 do
            if ui_stack[i] == w then table.remove(ui_stack, i) end
        end
        hooks[w] = nil
    end
    function UIManager:setDirty() end
    function UIManager:quit() W.quits = (W.quits or 0) + 1 end
    function UIManager:askForRestart(text) W.restart = text end
    function UIManager:preventStandby() self.prevented = self.prevented + 1 end
    function UIManager:allowStandby() self.prevented = self.prevented - 1 end
    UIManager.event_hook = { registerWidget = function(_, _name, w) hooks[w] = true end }
    function UIManager:suspend()
        self.suspends = self.suspends + 1
        W.device.screen_saver_mode = false
        W.saver:setup()
        W.saver:show()
        W.asleep = { drawn = W.saver.drawn, mode = W.device.screen_saver_mode,
                     type = G_reader_settings:readSetting("screensaver_type"),
                     message = G_reader_settings:readSetting("screensaver_show_message"), top = ui_stack[#ui_stack] }
        W.plugin:onSuspend()
    end
    W.ui, W.UI, W.tasks, W.hooks = ui_stack, UIManager, tasks, hooks

    local Network = { wifi = false, connected = false, comes_up_after = nil, enables = 0, disables = 0 }
    function Network:isWifiOn() return self.wifi end
    function Network:isConnected()
        if self.wifi and self.comes_up_at and W.clock >= self.comes_up_at then self.connected = true end
        return self.connected
    end
    function Network:enableWifi()
        self.enables = self.enables + 1
        self.wifi = true
        if self.comes_up_after then self.comes_up_at = W.clock + self.comes_up_after end
        G_reader_settings:makeTrue("wifi_was_on")
        return true
    end
    function Network:disableWifi()
        self.disables = self.disables + 1
        self.wifi, self.connected, self.comes_up_at = false, false, nil
    end
    W.net = Network

    local requests = {}
    W.requests = requests
    local replies = {}
    local JSON = {
        util = { InitArray = function(t) return t end },
        encode = function(t) return serialize(t) end,
        decode = function(s) return replies[s] or error("not JSON") end,
    }
    local function request(r)
        local path = r.url:gsub("^https?://[^/]+", "")
        local body = ""
        if r.source then
            while true do local chunk = r.source() if not chunk then break end body = body .. chunk end
        end
        if not Network.wifi or not Network.connected then return nil, "network unreachable" end
        requests[#requests + 1] = { method = r.method, path = path, body = body }
        local code, reply = W.server(r.method, path, body, r.headers)
        if not code then return nil, "connection reset" end
        local token = "reply" .. #requests
        replies[token] = reply
        r.sink(token)
        r.sink(nil)
        return 1, code, {}, "HTTP/1.1 " .. code
    end

    -- as KOReader's: setup() copies the settings, show() marks the reader asleep and draws
    local Saver = {}
    function Saver:setup()
        self.screensaver_type = G_reader_settings:readSetting("screensaver_type")
        self.show_message = G_reader_settings:readSetting("screensaver_show_message")
    end
    function Saver:show()
        W.device.screen_saver_mode = true
        self.drawn = nil
        if self.screensaver_type == "disable" and not self.show_message then return end
        self.drawn = self.screensaver_type
    end
    W.saver = Saver
    W.device = { model = "Test", screen = { getWidth = function() return 1264 end, getHeight = function() return 1680 end,
        scaleBySize = function(_, n) return n end }, hasKeys = function() return false end,
        isTouchDevice = function() return true end, input = { group = {} } }

    -- KOReader's statistics database, as far as the plugin asks it: W.stats holds its rows.
    local SQ3 = { open = function()
        return {
            exec = function(_, sql)
                if W.stats_broken then error("database is locked") end
                local name = sql:match("sqlite_master WHERE name = '([%w_]+)'")
                if name then
                    if name == "page_stat_data" then return { { name } } end
                    return nil
                end
                local from, to = sql:match("^SELECT coalesce%(sum%(duration%), 0%) FROM page_stat_data "
                    .. "WHERE start_time >= (%d+) AND start_time <= (%d+)$")
                if not from then error("unexpected query: " .. sql) end
                local sum = 0
                for _, r in ipairs(W.stats or {}) do
                    if r.start >= tonumber(from) and r.start <= tonumber(to) then sum = sum + r.duration end
                end
                return { { sum } }
            end,
            close = function() end,
        }
    end }

    local preload = {
        ["lua-ljsqlite3/init"] = SQ3,
        ["ui/screensaver"] = Saver,
        ["ffi/blitbuffer"] = { COLOR_WHITE = 0, COLOR_BLACK = 1, COLOR_DARK_GRAY = 2 },
        ["ui/widget/buttontable"] = widgetClass("buttons"),
        ["ui/widget/confirmbox"] = widgetClass("confirm"),
        ["ui/widget/infomessage"] = widgetClass("info"),
        ["ui/widget/inputdialog"] = widgetClass("input"),
        ["ui/widget/linewidget"] = widgetClass("line"),
        ["ui/widget/scrolltextwidget"] = widgetClass("scroll"),
        ["ui/widget/textwidget"] = widgetClass("text"),
        ["ui/widget/textboxwidget"] = widgetClass("textbox"),
        ["ui/widget/titlebar"] = widgetClass("titlebar"),
        ["ui/widget/verticalgroup"] = widgetClass("vgroup"),
        ["ui/widget/verticalspan"] = widgetClass("vspan"),
        ["ui/widget/menu"] = widgetClass("menu"),
        ["ui/widget/container/framecontainer"] = widgetClass("frame"),
        ["ui/widget/container/centercontainer"] = widgetClass("center"),
        ["ui/widget/container/inputcontainer"] = baseClass(),
        ["ui/widget/container/widgetcontainer"] = baseClass(),
        ["ui/uimanager"] = UIManager,
        ["ui/network/manager"] = Network,
        ["ui/font"] = { getFace = function() return {} end },
        ["ui/geometry"] = { new = function(_, o) return o end },
        ["ui/size"] = { line = { thick = 2 } },
        ["ui/event"] = { new = function(_, n) return { name = n } end },
        ["device"] = W.device,
        ["dispatcher"] = { registerAction = function() end },
        ["gettext"] = function(s) return s end,
        ["logger"] = { warn = function(...)
            local t = {} for i = 1, select("#", ...) do t[#t + 1] = tostring((select(i, ...))) end
            W.warnings[#W.warnings + 1] = table.concat(t, " ")
        end, info = function() end, dbg = function() end },
        ["dump"] = serialize,
        ["ffi/util"] = { template = function(s, ...)
            local args = { ... }
            return (s:gsub("%%(%d)", function(n) return tostring(args[tonumber(n)]) end))
        end, fsyncOpenedFile = function() end, fsyncDirectory = function() end },
        ["ffi/sha2"] = { md5 = function(s) return "md5:" .. s end, sha256 = sha256 },
        ["datastorage"] = { getSettingsDir = function() return TMP end },
        ["luasettings"] = { open = function(_, file)
            local ok, data = pcall(dofile, file)
            local s = settingsObject(file, ok and type(data) == "table" and data or {})
            s.flush = function(self)
                local f = assert(realOpen(self.file, "wb"))
                f:write("return " .. serialize(self.data))
                f:close()
            end
            return s
        end },
        ["libs/libkoreader-lfs"] = {
            attributes = function(path)
                local f = realOpen(path, "rb")
                if not f then return nil end
                f:close()
                return "file"
            end,
            dir = function(path)
                local names = {}
                for name in sh("ls -1A '" .. path .. "' 2>/dev/null"):gmatch("[^\n]+") do names[#names + 1] = name end
                local i = 0
                return function() i = i + 1 return names[i] end, {}
            end,
            mkdir = function(path) os.execute("mkdir -p '" .. path .. "'") return true end,
        },
        ["apps/reader/readerui"] = { showReader = function(_, file) W.opened[#W.opened + 1] = file end },
        ["socket.http"] = { request = request },
        ["socket"] = {},
        ["socket.url"] = { escape = function(s) return s end },
        ["socketutil"] = { set_timeout = function() end, reset_timeout = function() end },
        ["json"] = JSON,
        ["ltn12"] = {
            source = { string = function(s) local done return function() if done then return nil end done = true return s end end },
            sink = { table = function(t) return function(chunk) if chunk then t[#t + 1] = chunk end return 1 end end },
        },
    }
    for name, mod in pairs(preload) do
        package.loaded[name] = nil
        package.preload[name] = function() return mod end
    end
end

-- W.boot starts KOReader: fresh modules and screen, the same files and reader settings.
function W.boot(opts)
    opts = opts or {}
    for _, m in ipairs({ "main", "zmsync_store", "zmsync_vision", "zmsync_morning" }) do package.loaded[m] = nil end
    install()
    -- opts.root: a copy of the plugin folder, started the way KOReader starts it.
    local ZmSync
    if opts.root then
        W.path = W.path or package.path
        package.path = opts.root .. "?.lua;" .. W.path
        ZmSync = dofile(opts.root .. "main.lua")
    else
        ZmSync = require("main")
    end
    W.ZmSync = ZmSync
    local ui = { menu = { registerToMainMenu = function() end }, document = opts.document, statistics = opts.statistics, saveSettings = function() end }
    W.plugin = ZmSync:new{ ui = ui }
    W.run(0)
    return W.plugin
end

-- W.reset is a new reader: no files, default settings, a clock at the given local time.
function W.reset(clock)
    os.execute("rm -rf '" .. TMP .. "' && mkdir -p '" .. TMP .. "'")
    W.clock = clock
    W.opened, W.warnings, W.asleep, W.disk_full = {}, {}, nil, false
    W.stats, W.stats_broken = nil, false
    G_reader_settings = settingsObject("g", { lastfile = TMP .. "/book.epub", screensaver_type = "cover",
        screensaver_show_message = true, wifi_was_on = false })
    local f = assert(realOpen(TMP .. "/book.epub", "wb")) f:write("x") f:close()
    W.server = function() return 500, { message = "no server set" } end
end

-- W.run moves the clock on, running what was scheduled, in order.
function W.run(seconds)
    local target = W.clock + seconds
    while true do
        local best
        for i, t in ipairs(W.tasks) do
            if t.at <= target and (not best or t.at < W.tasks[best].at) then best = i end
        end
        if not best then break end
        local t = table.remove(W.tasks, best)
        W.clock = math.max(W.clock, t.at)
        t.fn()
    end
    W.clock = target
end

-- what is on the screen
function W.top() return W.ui[#W.ui] end
function W.screen(name)
    for i = #W.ui, 1, -1 do if W.ui[i].name == name then return W.ui[i] end end
end
function W.morning() return W.screen("zmsync_morning_screen") end
function W.button(label)
    local s = assert(W.morning(), "no morning screen")
    for _, row in ipairs(s.buttons) do
        for _, b in ipairs(row) do if b.text == label then return b end end
    end
    error("no button " .. label)
end
function W.touch() for w in pairs(W.hooks) do w:onInputEvent() end end

return W
