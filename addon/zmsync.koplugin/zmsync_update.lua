--[[
zmsync_update — "Update addon": fetch the plugin the server now has, check it, keep the old one.

Installed into the ZmSync plugin by zmsync_core:  require("zmsync_update")(ZmSync)

NEVER BY ITSELF. A sync only notes that a newer version exists; the person chooses it from the menu.

THE DOWNLOAD IS CHECKED TWICE. KOReader's ordinary HTTPS does not check the server's certificate,
and what comes down here is code, so this connection is made by hand: the certificate must chain to
a root in ca.pem (or the reader's own list) AND name the server asked for, or nothing is taken.
Then every file must match its sha256 and compile. The new files go into their own folder; only the
last step, renaming "current", switches to them (see main.lua for going back).
]]

local ConfirmBox = require("ui/widget/confirmbox")
local InfoMessage = require("ui/widget/infomessage")
local UIManager = require("ui/uimanager")
local logger = require("logger")
local sha256 = require("ffi/sha2").sha256
local _ = require("gettext")
local T = require("ffi/util").template

-- The loader and the plugin's description are not updated.
local FIXED = { ["main.lua"] = true, ["_meta.lua"] = true }
local SYSTEM_CA = { "/etc/ssl/certs/ca-certificates.crt", "/etc/ssl/cert.pem", "/etc/pki/tls/certs/ca-bundle.crt" }

return function(ZmSync)

local function lfs() return require("libs/libkoreader-lfs") end

local function readFile(path)
    local f = io.open(path, "rb")
    if not f then return nil end
    local s = f:read("*a")
    f:close()
    return s
end

local function writeFile(path, text)
    local tmp = path .. ".new"
    local f, err = io.open(tmp, "wb")
    if not f then return false, err end
    local ok, werr = f:write(text)
    if ok then ok, werr = f:flush() end
    if ok then pcall(require("ffi/util").fsyncOpenedFile, f) end
    local closed, cerr = f:close()
    if not ok or not closed then os.remove(tmp) return false, werr or cerr end
    local moved, merr = os.rename(tmp, path)
    if not moved then os.remove(tmp) return false, merr end
    pcall(require("ffi/util").fsyncDirectory, path)
    return true
end

-- versionOf is the server's way of naming a set of files: the hash of their names and hashes.
local function versionOf(hashes)
    local names = {}
    for name in pairs(hashes) do names[#names + 1] = name end
    table.sort(names)
    local lines = {}
    for _i, name in ipairs(names) do lines[#lines + 1] = name .. " " .. hashes[name] .. "\n" end
    return sha256(table.concat(lines)):sub(1, 16)
end

-- installedVersion names the files that are running.
function ZmSync:installedVersion()
    if self._installed then return self._installed end
    local dir, hashes = self.code_dir, {}
    if not dir then return nil end
    local ok, iter, state = pcall(lfs().dir, (dir:gsub("/$", "")))
    if not ok then return nil end
    for name in iter, state do
        if (name:match("%.lua$") or name == "ca.pem") and not FIXED[name] then
            local body = readFile(dir .. name)
            if body then hashes[name] = sha256(body) end
        end
    end
    self._installed = versionOf(hashes)
    return self._installed
end

-- noteAddonVersion keeps what a sync said the server has.
function ZmSync:noteAddonVersion(v)
    if type(v) == "string" and v:match("^%w+$") then self.settings:saveSetting("addon_latest", v) end
end

-- rejectedVersion is the last version the loader had to leave.
function ZmSync:rejectedVersion()
    local s = self.plugin_root and io.open(self.plugin_root .. "rejected", "rb")
    if not s then return nil end
    local v = (s:read("*a") or ""):match("^%w+")
    s:close()
    return v
end

function ZmSync:updateReady()
    local latest = self.settings:readSetting("addon_latest")
    return latest ~= nil and latest ~= self:installedVersion() and latest ~= self:rejectedVersion()
end

-- ── the checked connection ───────────────────────────────────────────────────

-- nameMatches: a certificate name covers host; "*." covers exactly one label.
local function nameMatches(pattern, host)
    pattern, host = pattern:lower(), host:lower()
    if pattern == host then return true end
    local suffix = pattern:match("^%*(%..+)$")
    if not suffix or #host <= #suffix or host:sub(-#suffix) ~= suffix then return false end
    return not host:sub(1, #host - #suffix):find(".", 1, true)
end

local function certificateNames(cert, host)
    local ext = cert:extensions()
    local san = ext and ext["2.5.29.17"]
    for _i, name in ipairs(san and san.dNSName or {}) do
        if nameMatches(name, host) then return true end
    end
    return false
end

-- checkedGet is an HTTPS GET that fails unless the certificate is good for this host. It returns the
-- body, or nil and why.
function ZmSync:checkedGet(path, cafile)
    local socket = require("socket")
    local ssl = require("ssl")
    local host, port = self:server():match("^https://([^/:]+):?(%d*)")
    if not host then return nil, _("updates need an https server") end
    local tcp = socket.tcp()
    tcp:settimeout(20)
    local ok, err = tcp:connect(host, tonumber(port) or 443)
    if not ok then tcp:close() return nil, err end
    local conn
    conn, err = ssl.wrap(tcp, { mode = "client", protocol = "any", verify = "peer", cafile = cafile,
        options = { "all", "no_sslv2", "no_sslv3", "no_tlsv1", "no_tlsv1_1" } })
    if not conn then tcp:close() return nil, err end
    conn:sni(host)
    conn:settimeout(20)
    ok, err = conn:dohandshake()
    if not ok then conn:close() return nil, T(_("the server's certificate was refused (%1)"), tostring(err)) end
    local cert = conn:getpeercertificate()
    if not conn:getpeerverification() or not cert or not certificateNames(cert, host) then
        conn:close()
        return nil, _("the server's certificate is not for this server")
    end
    conn:send("GET " .. path .. " HTTP/1.0\r\nHost: " .. host .. "\r\nAuthorization: Bearer " .. self:token()
        .. "\r\nX-KOReader-Token: " .. self:token() .. "\r\nConnection: close\r\n\r\n")
    local reply, why, partial = conn:receive("*a")
    conn:close()
    reply = reply or partial
    if not reply then return nil, why end
    local status, headers, body = reply:match("^HTTP/%d%.%d (%d+)[^\r\n]*\r\n(.-\r\n)\r\n(.*)$")
    if status ~= "200" then return nil, T(_("HTTP %1"), tostring(status or "?")) end
    local length = tonumber(headers:lower():match("content%-length: *(%d+)"))
    if length and #body ~= length then return nil, _("the download was cut short") end
    return body
end

function ZmSync:downloadAddon()
    local lists = { self.code_dir .. "ca.pem" }
    for _i, p in ipairs(SYSTEM_CA) do
        if readFile(p) then lists[#lists + 1] = p break end
    end
    local body, why
    for _i, cafile in ipairs(lists) do
        body, why = self:checkedGet("/api/addon", cafile)
        if body then return body end
    end
    return nil, why
end

-- ── installing ───────────────────────────────────────────────────────────────

local function removeDir(dir)
    local ok, iter, state = pcall(lfs().dir, dir)
    if ok then
        for name in iter, state do
            if name ~= "." and name ~= ".." then os.remove(dir .. "/" .. name) end
        end
    end
    os.remove(dir)
end

-- installAddon checks a downloaded answer and switches to it. It returns the version, or nil and why;
-- on any failure what is running stays exactly as it was.
function ZmSync:installAddon(raw)
    local ok, res = pcall(require("json").decode, raw)
    if not ok or type(res) ~= "table" or res.ok ~= true or type(res.files) ~= "table" then
        return nil, _("the reply could not be read")
    end
    local hashes, files = {}, {}
    for _i, f in ipairs(res.files) do
        local name = tostring(f.name)
        if not (name:match("^zmsync_[%w_]+%.lua$") or name == "ca.pem") or type(f.body) ~= "string" then
            return nil, T(_("unexpected file %1"), name)
        end
        if sha256(f.body) ~= f.sha256 then return nil, T(_("%1 arrived damaged"), name) end
        if name:match("%.lua$") then
            local chunk, cerr = loadstring(f.body, name)
            if not chunk then return nil, T(_("%1 does not compile: %2"), name, tostring(cerr)) end
        end
        hashes[name], files[name] = f.sha256, f.body
    end
    -- The whole set or nothing: a missing file would be taken from the copy on the reader, and the
    -- two were never run together.
    local needed = { "ca.pem" }
    for _i, m in ipairs(self.loader_modules) do needed[#needed + 1] = m .. ".lua" end
    for _i, name in ipairs(needed) do
        if not files[name] then return nil, T(_("the reply lacks %1"), name) end
    end
    local v = versionOf(hashes)
    if v ~= res.version then return nil, _("the files do not match their version") end
    if v == self:installedVersion() then return nil, _("that version is already installed") end
    if v == self:rejectedVersion() then
        return nil, _("that version did not start on this reader. Copy the folder again to retry it")
    end

    local root = self.plugin_root
    local final = root .. "versions/" .. v
    -- Written beside its place, so that a failure can only remove what was written here.
    local dir = final .. ".new"
    lfs().mkdir(root .. "versions")
    removeDir(dir)
    lfs().mkdir(dir)
    for name, body in pairs(files) do
        local wrote, werr = writeFile(dir .. "/" .. name, body)
        if not wrote then
            removeDir(dir)
            return nil, T(_("could not write: %1"), tostring(werr))
        end
    end
    removeDir(final)
    if not os.rename(dir, final) then return nil, _("could not write") end
    -- The one that runs now becomes "previous", then "current" moves. A power cut between the two
    -- leaves the running version current.
    local was = self.code_version
    if was then
        if not writeFile(root .. "previous", was) then return nil, _("could not write") end
    else
        os.remove(root .. "previous")
    end
    -- "copied" comes with every copy of the folder; its absence says the version is newer than the copy.
    os.remove(root .. "copied")
    if readFile(root .. "copied") then return nil, _("could not write") end
    if not writeFile(root .. "base", self.shipped_id) or not writeFile(root .. "trial", "0") or not writeFile(root .. "current", v) then
        os.remove(root .. "trial")
        return nil, _("could not write")
    end
    -- Only the new one and the one it replaces are kept.
    local listed, iter, state = pcall(lfs().dir, root .. "versions")
    if listed then
        local old = {}
        for name in iter, state do
            if name ~= "." and name ~= ".." and name ~= v and name ~= was then old[#old + 1] = name end
        end
        for _i, name in ipairs(old) do removeDir(root .. "versions/" .. name) end
    end
    return v
end

function ZmSync:updateAddon()
    local raw, why = self:downloadAddon()
    local v
    if raw then v, why = self:installAddon(raw) end
    if not v then
        logger.warn("zmsync: update:", why)
        UIManager:show(InfoMessage:new{ text = T(_("Not updated: %1"), tostring(why)) })
        return
    end
    UIManager:askForRestart(_("The new version is installed. Restart KOReader to use it."))
end

-- previousVersion goes back to what ran before the last update.
function ZmSync:previousVersion()
    local root = self.plugin_root
    local prev = readFile(root .. "previous")
    prev = prev and prev:match("^%w+")
    if prev then
        if not writeFile(root .. "current", prev) then
            UIManager:show(InfoMessage:new{ text = _("Could not write.") })
            return
        end
    else
        os.remove(root .. "current")
    end
    os.remove(root .. "previous")
    os.remove(root .. "trial")
    UIManager:askForRestart(_("Restart KOReader to use the previous version."))
end

function ZmSync:updateMenu()
    return {
        {
            text_func = function()
                if self:updateReady() then return _("Update addon (a new version is ready)") end
                return _("Update addon")
            end,
            enabled_func = function() return self:isPaired() end,
            callback = function()
                UIManager:show(ConfirmBox:new{
                    text = self:updateReady() and _("Fetch and install the new version? The one running now is kept.")
                        or _("No newer version has been reported. Check the server and install if it differs?"),
                    ok_text = _("Update"),
                    ok_callback = function() self:updateAddon() end,
                })
            end,
        },
        {
            text = _("Go back to the previous addon version"),
            enabled_func = function() return self.code_version ~= nil end,
            callback = function()
                UIManager:show(ConfirmBox:new{
                    text = _("Go back to the version before the last update?"),
                    ok_text = _("Go back"),
                    ok_callback = function() self:previousVersion() end,
                })
            end,
        },
    }
end

end
