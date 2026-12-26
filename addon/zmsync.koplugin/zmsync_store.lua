--[[
zmsync_store — files this plugin cannot afford to lose half of.

KOReader's LuaSettings truncates its file and writes it again, so a full disk or a power loss in
the middle leaves half a file. The grade queue, the card deck, the morning packet and the
procedure's state are written here instead: to a second file, pushed to the disk, then renamed
over the first. Whenever the write fails or is interrupted, the old file is still whole.
]]

local dump = require("dump")
local ffiUtil = require("ffi/util")
local logger = require("logger")

local M = {}

local function encode(path, data)
    return "-- " .. path .. "\nreturn " .. dump(data, nil, true) .. "\n"
end

-- writeAtomic replaces path with text, or leaves it as it was. Returns true, or false and why.
function M.writeAtomic(path, text)
    local tmp = path .. ".new"
    local f, err = io.open(tmp, "wb")
    if not f then return false, err end
    local ok, werr = f:write(text)
    if ok then ok, werr = f:flush() end
    if ok then pcall(ffiUtil.fsyncOpenedFile, f) end
    local closed, cerr = f:close()
    if not ok or not closed then
        os.remove(tmp)
        return false, werr or cerr
    end
    local moved, merr = os.rename(tmp, path)
    if not moved then
        os.remove(tmp)
        return false, merr
    end
    pcall(ffiUtil.fsyncDirectory, path)
    return true
end

-- save writes a table so that load gets it back.
function M.save(path, data)
    local ok, err = M.writeAtomic(path, encode(path, data))
    if not ok then logger.warn("zmsync: could not write", path, err) end
    return ok, err
end

-- load is the table in path, or nil when there is none or it cannot be read.
function M.load(path)
    local ok, data = pcall(dofile, path)
    if ok and type(data) == "table" then return data end
    return nil
end

-- atomic makes a LuaSettings object write the safe way.
function M.atomic(settings)
    settings.flush = function(s)
        M.save(s.file, s.data)
        return s
    end
    return settings
end

return M
