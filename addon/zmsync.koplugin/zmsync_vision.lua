--[[
zmsync_vision — reviewing your Vision cards on the reader.

Installed into the ZmSync plugin by main.lua:  require("zmsync_vision")(ZmSync)

WHAT LIVES WHERE
----------------
The server owns the deck and the schedule: what is due, what a grade does. This side keeps three
things, all in the plugin's own settings so that review works with no network and across days:

  * the DECK   (zmsync_deck.lua)   the cards due through a few days ahead, and the category tree,
                                   as of the last time the reader was online;
  * the BUFFER (zmsync.lua)        every grade given, with the card, the grade and WHEN it was given
                                   (device local time with its UTC offset), in the order given;
  * DONE       (zmsync.lua)        the cards graded since that deck was fetched, hidden until the
                                   next refresh, because the server, not the device, schedules them.

BROWSING
--------
Any category can also be BROWSED, due or not: its cards a screen at a time, page forward and back,
"Show answer" on a card that has one, and no grade controls. Browsing never grades, queues or
reschedules anything and sends nothing to the server except reading requests. Tapping a category
with nothing due opens it in browse; HOLDING any row browses it, whatever is due. The deck keeps a
bounded copy of the cards (BROWSE_KEEP, refreshed whenever the deck is) so browsing works offline;
a category the copy does not hold whole is read from the server while online.

A grade is stored at once and the screen moves on; nothing waits for the network. The buffer is
sent, in order, whenever the network comes up, when Vision cards opens, when it is left, and from
"Sync grades now". An entry leaves the buffer only after the server has ACCEPTED it (a reply of
duplicate or stale is an acceptance: the server already has it, or a later review has overtaken
it). A grade that cannot be sent stays, in its place. The count is always on the menu.

SCREENS
-------
Every screen here is full-screen and borderless: no floating window and no margin frame. The
category list is a KOReader Menu that covers the screen. A card screen is VisionScreen below: a
title bar, then 1 to 4 blocks that share the height, each with its own words, its own
"Show answer" and its own grade row. No animation; a change refreshes the screen once.
]]

local Blitbuffer = require("ffi/blitbuffer")
local ButtonTable = require("ui/widget/buttontable")
local Device = require("device")
local Font = require("ui/font")
local FrameContainer = require("ui/widget/container/framecontainer")
local Geom = require("ui/geometry")
local InfoMessage = require("ui/widget/infomessage")
local InputContainer = require("ui/widget/container/inputcontainer")
local LineWidget = require("ui/widget/linewidget")
local LuaSettings = require("luasettings")
local ScrollTextWidget = require("ui/widget/scrolltextwidget")
local Size = require("ui/size")
local TextWidget = require("ui/widget/textwidget")
local TitleBar = require("ui/widget/titlebar")
local UIManager = require("ui/uimanager")
local VerticalGroup = require("ui/widget/verticalgroup")
local VerticalSpan = require("ui/widget/verticalspan")
local DataStorage = require("datastorage")
local _ = require("gettext")
local store = require("zmsync_store")
local T = require("ffi/util").template

local Screen = Device.screen

local GRADES = {
    { id = "forgot", label = _("Forgot") },
    { id = "hard", label = _("Hard") },
    { id = "good", label = _("Good") },
    { id = "easy", label = _("Easy") },
}
local function gradeLabel(id)
    for _i, g in ipairs(GRADES) do
        if g.id == id then return g.label end
    end
    return tostring(id)
end

local DECK_FILE = DataStorage:getSettingsDir() .. "/zmsync_deck.lua"
local DECK_LIMIT = 400          -- cards asked for in one deck
local BROWSE_KEEP = 600         -- cards kept on the reader for offline browsing, all categories together
local BROWSE_PAGE = 200         -- cards asked for in one request of the browse copy (the server's page cap)
local BROWSE_LIVE_MAX = 1000    -- cards read live when a category is browsed online and the copy lacks it
local DEFAULT_DAYS = 7
local MAX_DAYS = 14
local DEFAULT_PER_SCREEN = 1
local MAX_PER_SCREEN = 4
-- Type size by cards per screen: one card is read from arm's length, four are a list.
local FONT_SIZE = { [1] = 30, [2] = 26, [3] = 23, [4] = 20 }
local ROW_TOGGLE_FROM = 0.78    -- a tap this far along a row (0 to 1) toggles it; before, it opens it

-- ── small helpers ────────────────────────────────────────────────────────────

local function today() return os.date("%Y-%m-%d") end
local function daysAhead(n) return os.date("%Y-%m-%d", os.time() + n * 86400) end

-- stamp is the device's local time with its UTC offset, RFC 3339: 2026-12-13T16:05:03+01:00.
local function stamp(self)
    local z = os.date("%z")
    local zone
    if type(z) == "string" and z:match("^[+-]%d%d%d%d$") then
        zone = z:sub(1, 3) .. ":" .. z:sub(4, 5)
    else
        local off = self:utcOffset()
        local sign = off < 0 and "-" or "+"
        off = math.abs(off)
        zone = string.format("%s%02d:%02d", sign, math.floor(off / 3600), math.floor(off % 3600 / 60))
    end
    return os.date("%Y-%m-%dT%H:%M:%S") .. zone
end

-- networkDown is true only when KOReader positively knows there is no connection (wifi off), so a
-- reader with wifi switched off skips the waiting and goes straight to its stored deck.
local function networkDown()
    local ok, NetworkMgr = pcall(require, "ui/network/manager")
    if not ok or not NetworkMgr or not NetworkMgr.isConnected then return false end
    local ok2, connected = pcall(NetworkMgr.isConnected, NetworkMgr)
    return ok2 and connected == false
end

local function lower(s) return tostring(s or ""):lower() end

-- pathHas: path starts with prefix, names compared without regard to case (as vision counts them).
local function pathHas(path, prefix)
    if type(path) ~= "table" then return #prefix == 0 end
    for i = 1, #prefix do
        if lower(path[i]) ~= lower(prefix[i]) then return false end
    end
    return true
end

return function(ZmSync)

-- ── settings ─────────────────────────────────────────────────────────────────

function ZmSync:visionPerScreen()
    local n = tonumber(self.settings:readSetting("vision_per_screen")) or DEFAULT_PER_SCREEN
    return math.max(1, math.min(MAX_PER_SCREEN, math.floor(n)))
end

function ZmSync:visionDays()
    local n = tonumber(self.settings:readSetting("vision_days")) or DEFAULT_DAYS
    return math.max(0, math.min(MAX_DAYS, math.floor(n)))
end

function ZmSync:visionDeckStore()
    if not self._deck_store then self._deck_store = store.atomic(LuaSettings:open(DECK_FILE)) end
    return self._deck_store
end

function ZmSync:visionDeck()
    return self:visionDeckStore():readSetting("deck")
end

function ZmSync:visionBuffer()
    return self.settings:readSetting("vision_buffer") or {}
end

function ZmSync:pendingGrades()
    return #self:visionBuffer()
end

function ZmSync:pendingText()
    local n = self:pendingGrades()
    if n == 0 then return _("No grades waiting to sync") end
    if n == 1 then return _("1 grade waiting to sync") end
    return T(_("%1 grades waiting to sync"), tostring(n))
end

local function doneSet(self)
    return self.settings:readSetting("vision_done") or {}
end

function ZmSync:showDaysDialog(touchmenu_instance)
    local SpinWidget = require("ui/widget/spinwidget")
    UIManager:show(SpinWidget:new{
        title_text = _("Days to keep ready"),
        info_text = T(_("Cards due in the next days are kept on the reader, so you can review offline. 0 to %1."), tostring(MAX_DAYS)),
        value = self:visionDays(), value_min = 0, value_max = MAX_DAYS, value_step = 1, value_hold_step = 7,
        default_value = DEFAULT_DAYS,
        callback = function(spin)
            self.settings:saveSetting("vision_days", spin.value)
            self.settings:flush()
            if touchmenu_instance then touchmenu_instance:updateItems() end
        end,
    })
end

-- ── the buffer ───────────────────────────────────────────────────────────────

-- bufferGrade stores one grade at once, then the caller moves on. Nothing here touches the network.
function ZmSync:bufferGrade(card, grade)
    local entries = self:visionBuffer()
    local seq = (tonumber(self.settings:readSetting("vision_seq")) or 0) + 1
    entries[#entries + 1] = { id = card.id, grade = grade, reviewed_at = stamp(self), n = seq }
    local done = doneSet(self)
    done[card.id] = true
    self.settings:saveSetting("vision_seq", seq)
    self.settings:saveSetting("vision_buffer", entries)
    self.settings:saveSetting("vision_done", done)
    self.settings:flush()
end

-- flushGrades sends the buffer in the order it was given and returns how many left it.
--
-- An entry is dropped only once the server has accepted it. Nothing else removes one. If the server
-- cannot be reached at all, the rest wait their turn untouched. If it ANSWERS with an error for one
-- entry, that entry stays and so does any later grade of the same card (the order of a card's own
-- grades matters); the other cards' grades go on.
function ZmSync:flushGrades()
    if self._flushing or not self:isPaired() then return 0 end
    local entries = self:visionBuffer()
    if #entries == 0 or networkDown() then return 0 end
    self._flushing = true
    local sent, keep, blocked = 0, {}, {}
    local stop = false
    for _i, e in ipairs(entries) do
        if stop or blocked[e.id] then
            keep[#keep + 1] = e
        else
            local ok, res, code = self:post("/api/vision/grade",
                { id = e.id, grade = e.grade, reviewed_at = e.reviewed_at }, self:token())
            if ok then
                sent = sent + 1
            else
                e.last_error = tostring(res)
                keep[#keep + 1] = e
                if code == nil then stop = true else blocked[e.id] = true end
            end
        end
    end
    self._flushing = false
    self.settings:saveSetting("vision_buffer", keep)
    self.settings:flush()
    return sent
end

function ZmSync:syncGradesNow()
    if not self:isPaired() then
        UIManager:show(InfoMessage:new{ text = _("Pair first. Use \"Pair this device…\" in this menu.") })
        return
    end
    local before = self:pendingGrades()
    if before == 0 then
        UIManager:show(InfoMessage:new{ text = _("No grades waiting to sync."), timeout = 3 })
        return
    end
    local sent = self:flushGrades()
    local left = self:pendingGrades()
    local text
    if left == 0 then
        text = T(_("Sent %1. No grades waiting."), tostring(sent))
    else
        local why = ""
        for _i, e in ipairs(self:visionBuffer()) do
            if e.last_error then why = "\n" .. e.last_error break end
        end
        text = T(_("Sent %1. %2 still waiting to sync.%3"), tostring(sent), tostring(left), why)
    end
    UIManager:show(InfoMessage:new{ text = text })
end

-- ── the deck ─────────────────────────────────────────────────────────────────

-- refreshDeck fetches the category tree and the cards due through the days ahead, and keeps them.
-- It returns ok, or false with the reason and the HTTP status (nil when nothing answered).
function ZmSync:refreshDeck()
    if networkDown() then return false, _("no network"), nil end
    local ok, tree, code = self:get("/api/vision/tree", self:token())
    if not ok then return false, tree, code end
    local through = daysAhead(self:visionDays())
    local ok2, due, code2 = self:get("/api/vision/due?limit=" .. DECK_LIMIT .. "&through=" .. through, self:token())
    if not ok2 then return false, due, code2 end

    -- The copy of every card for offline browsing. If it cannot be read the last one is kept: the
    -- review deck above must not fail because browsing's copy did.
    local old = self:visionDeck()
    local browse = self:fetchBrowseSet(BROWSE_KEEP)
    if browse == nil and old then browse = old.browse end

    local store = self:visionDeckStore()
    store:saveSetting("deck", {
        fetched_on = today(), fetched_at = os.time(), through = through,
        nodes = tree.nodes or {}, cards = due.cards or {},
        count = tonumber(tree.count) or 0, browse = browse,
    })
    store:flush()
    -- The server now schedules everything it has been sent. What is still in the buffer has not been
    -- sent, so those cards stay hidden; everything else comes back as the server says.
    local done = {}
    for _i, e in ipairs(self:visionBuffer()) do done[e.id] = true end
    self.settings:saveSetting("vision_done", done)
    self.settings:flush()
    return true
end

-- browsePath is a category's path for /api/vision/cards: the tree row's `at`, URL-escaped. "" for every category.
local function browseQuery(at, limit, offset)
    local url = require("socket.url")
    local q = "limit=" .. limit .. "&offset=" .. offset
    if at and at ~= "" then q = "path=" .. url.escape(at) .. "&" .. q end
    return "/api/vision/cards?" .. q
end

-- fetchCards reads up to `max` cards of a category (at "" = all), a page at a time, from the server. It returns
-- cards, total, or nil and the reason when any page could not be read. It only reads.
function ZmSync:fetchCards(at, max)
    local cards, total, offset = {}, nil, 0
    while #cards < max do
        local want = math.min(BROWSE_PAGE, max - #cards)
        local ok, res, code = self:get(browseQuery(at, want, offset), self:token())
        if not ok then return nil, res, code end
        total = tonumber(res.total) or total or 0
        local got = res.cards or {}
        for _i, c in ipairs(got) do cards[#cards + 1] = c end
        offset = offset + want
        if #got < want or offset >= total then break end
    end
    return cards, total or #cards
end

-- fetchBrowseSet is the bounded copy kept for offline browsing: nil when it could not be read.
function ZmSync:fetchBrowseSet(keep)
    local cards, total = self:fetchCards("", keep)
    if not cards then return nil end
    return { cards = cards, total = total, fetched_at = os.time() }
end

local function isDue(card, day, done)
    if done[card.id] then return false end
    local on = card.due_on
    return on == nil or on == "" or on <= day
end

-- deckCards is the cards due by this device's today, narrowed to a category, in the server's order.
function ZmSync:deckCards(prefix)
    local deck = self:visionDeck()
    if not deck then return {} end
    local day, done, out = today(), doneSet(self), {}
    for _i, c in ipairs(deck.cards or {}) do
        if isDue(c, day, done) and pathHas(c.path, prefix or {}) then
            out[#out + 1] = c
        end
    end
    return out
end

-- ── the category list ────────────────────────────────────────────────────────

-- rowText is a category row: "Name · N due · M cards". M is how many cards the category holds, due or not.
local function cardsText(n)
    n = tonumber(n) or 0
    if n == 1 then return _("1 card") end
    return T(_("%1 cards"), tostring(n))
end
local function rowText(name, due, count)
    return T(_("%1 · %2 due · %3"), name, tostring(due), cardsText(count))
end

-- The expanded rows are remembered while the plugin runs.
local function expandedSet(self)
    self._vision_expanded = self._vision_expanded or {}
    return self._vision_expanded
end

-- categoryRows builds the Menu's rows from the stored tree: the top level, and the next level of any
-- row that has been opened. Due counts are worked out here from the deck, so they are the same with
-- or without a network and drop as cards are graded.
function ZmSync:categoryRows()
    local deck = self:visionDeck() or { nodes = {}, cards = {} }
    local day, done = today(), doneSet(self)
    local function dueUnder(prefix)
        local n = 0
        for _i, c in ipairs(deck.cards or {}) do
            if isDue(c, day, done) and pathHas(c.path, prefix) then n = n + 1 end
        end
        return n
    end
    local total = tonumber(deck.count)
    if not total then
        total = 0
        for _i, n in ipairs(deck.nodes or {}) do
            if (n.depth or 0) == 0 then total = total + (tonumber(n.count) or 0) end
        end
    end
    local rows = {
        { text = rowText(_("All"), dueUnder({}), total), name = _("All"), path = {}, at = "", count = total, due = dueUnder({}) },
    }
    local nodes, expanded = deck.nodes or {}, expandedSet(self)
    local hide_below -- while set, rows deeper than this belong to a closed row
    for i, n in ipairs(nodes) do
        local depth = n.depth or 0
        if hide_below and depth > hide_below then goto continue end
        hide_below = nil
        do
            local nxt = nodes[i + 1]
            local has_children = nxt ~= nil and (nxt.depth or 0) > depth
            local open = has_children and expanded[n.at] == true
            rows[#rows + 1] = {
                text = string.rep("    ", depth) .. rowText(n.name or "", dueUnder(n.path or {}), n.count),
                mandatory = has_children and (open and "▾" or "▸") or nil,
                name = n.name, path = n.path or {}, key = n.at, toggle = has_children,
                at = n.at or "", count = tonumber(n.count) or 0, due = dueUnder(n.path or {}),
            }
            if has_children and not open then hide_below = depth end
        end
        ::continue::
    end
    return rows
end

function ZmSync:categoryTitle()
    local title = _("Vision cards")
    if self._vision_status then title = title .. " · " .. self._vision_status end
    local n = self:pendingGrades()
    if n > 0 then title = title .. " · " .. T(_("%1 to sync"), tostring(n)) end
    return title
end

-- showVisionCategories draws the list from what is stored. It makes no request.
function ZmSync:showVisionCategories()
    local Menu = require("ui/widget/menu")
    local menu
    menu = Menu:new{
        title = self:categoryTitle(),
        item_table = self:categoryRows(),
        -- Full-screen and borderless: nothing of the file manager shows round it.
        is_borderless = true,
        is_popout = false,
        covers_fullscreen = true,
        title_bar_fm_style = true,
        subtitle = _("Tap a row to review it. Hold a row to browse it."),
        width = Screen:getWidth(),
        height = Screen:getHeight(),
        -- Handled here, not through each row's callback, so a tap's position is known: the right
        -- edge of a row that has rows under it opens or closes it; anywhere else opens the category.
        onMenuSelect = function(_menu, item, pos)
            if item.toggle and type(pos) == "table" and (pos.x or 0) >= ROW_TOGGLE_FROM then
                local expanded = expandedSet(self)
                expanded[item.key] = not expanded[item.key] or nil
                local rows = self:categoryRows()
                local at = 1
                for i, r in ipairs(rows) do
                    if r.key == item.key then at = i end
                end
                menu:switchItemTable(self:categoryTitle(), rows, at)
                return true
            end
            self:startVisionSession(menu, item)
            return true
        end,
        -- A hold browses the category, whatever is due in it.
        onMenuHold = function(_menu, item)
            self:startBrowse(menu, item)
            return true
        end,
    }
    self._vision_menu = menu
    UIManager:show(menu)
end

-- showVisionCards is the entry from the menu: send what is waiting, bring the deck up to date if the
-- network allows, and show the categories. Offline, it shows the deck it has.
function ZmSync:showVisionCards()
    if not self:isPaired() then
        UIManager:show(InfoMessage:new{
            text = _("Pair first. Use \"Pair this device…\" in this menu, then open Vision cards again.") })
        return
    end
    self:flushGrades()
    local ok, err, code = self:refreshDeck()
    self._vision_status = nil
    if not ok then
        if self:visionDeck() == nil then
            self:visionFailed(_("Could not load the categories"), err)
            return
        end
        if code == nil then
            self._vision_status = _("offline")
        else
            self._vision_status = _("not refreshed")
            self:visionFailed(_("Could not refresh the cards"), err)
        end
    end
    self:showVisionCategories()
end

function ZmSync:visionFailed(what, res)
    UIManager:show(InfoMessage:new{ text = T(_("%1: %2"), what, res or _("no reply")) })
end

-- ── a session: the cards of one category, a screen at a time ─────────────────

function ZmSync:startVisionSession(menu, item)
    local cards = self:deckCards(item.path)
    if #cards == 0 then
        -- Nothing to review here: show its cards instead of a dead end.
        self:startBrowse(menu, item)
        return
    end
    if menu then UIManager:close(menu) end
    local s = { cards = cards, pos = 1, per = self:visionPerScreen(), name = item.name }
    self:showVisionScreen(s)
end

-- plain strips simple markdown emphasis from card text and keeps the words: **x**, __x__, *x*, _x_,
-- `x`, and the "# " of a heading. An underscore or asterisk inside a word, or a lone "*" with spaces
-- round it (a sum, a list bullet), is left alone.
local function plain(text)
    local s = "\n" .. tostring(text or "") .. "\n"
    s = s:gsub("\n#+[ \t]+", "\n")
    s = s:gsub("%*%*([^%s][^\n]-)%*%*", "%1")
    s = s:gsub("([^%w_])__([^%s_][^\n]-)__([^%w_])", "%1%2%3")
    s = s:gsub("([^%w_])__([^%s_][^\n]-)__([^%w_])", "%1%2%3")
    for _i = 1, 2 do -- twice: neighbouring matches share the character between them
        s = s:gsub("([^%w_%*])%*([^%s%*][^%*\n]-)%*([^%w_%*])", "%1%2%3")
        s = s:gsub("([^%w_])_([^%s_][^_\n]-)_([^%w_])", "%1%2%3")
    end
    s = s:gsub("`([^`\n]+)`", "%1")
    return (s:sub(2, -2))
end
-- plainText is exposed for the test suite.
function ZmSync:plainText(text) return plain(text) end

-- cardText is what a block shows. A card with a prompt and an answer shows the prompt alone until
-- "Show answer"; any other card is drawn whole. Where it is from is NOT part of it: it is a small,
-- muted line under the words (block.from), and never the answer.
local function cardText(card, revealed)
    local text = plain(card.front or card.text or "")
    if (card.note or "") ~= "" then text = text .. "\n\n" .. plain(card.note) end
    if revealed and (card.back or "") ~= "" then text = text .. "\n\n----------\n\n" .. plain(card.back) end
    return text
end

local function screenTitle(s, blocks)
    local first, last = s.pos, s.pos + #blocks - 1
    local range
    if first == last then
        range = T(_("%1 of %2"), tostring(first), tostring(#s.cards))
    else
        range = T(_("%1-%2 of %3"), tostring(first), tostring(last), tostring(#s.cards))
    end
    if s.browse then return T(_("%1 · %2"), s.name or _("All"), range) end
    return range
end

local function makeBlocks(s)
    local blocks = {}
    for i = s.pos, math.min(s.pos + s.per - 1, #s.cards) do
        local card = s.cards[i]
        blocks[#blocks + 1] = {
            card = card, has_back = (card.back or "") ~= "", revealed = false, graded = nil,
            text = cardText(card, false), from = card.from or "",
        }
    end
    return blocks
end

-- VisionScreen is the card screen: full-screen, no window, 1 to 4 blocks.
local VisionScreen = InputContainer:extend{
    name = "zmsync_vision_screen",
    covers_fullscreen = true,
    title = "",
    blocks = nil,
    font_size = 30,
    on_reveal = nil, -- function(i)
    on_grade = nil,  -- function(i, grade_id)
    on_close = nil,  -- function()
    -- Browsing: no grades. A block shows "Show answer" if it has one, and a Previous / Next row pages.
    browse = false,
    on_prev = nil,   -- function()
    on_next = nil,   -- function()
    can_prev = false,
    can_next = false,
}

function VisionScreen:init()
    self.dimen = Geom:new{ x = 0, y = 0, w = Screen:getWidth(), h = Screen:getHeight() }
    if Device:hasKeys() then
        self.key_events = { Close = { { Device.input.group.Back } } }
        if self.browse then
            local g = Device.input.group
            if g.PgFwd then self.key_events.BrowseNext = { { g.PgFwd } } end
            if g.PgBack then self.key_events.BrowsePrev = { { g.PgBack } } end
        end
    end
    if self.browse and Device:isTouchDevice() then
        local GestureRange = require("ui/gesturerange")
        self.ges_events = { BrowseSwipe = { GestureRange:new{ ges = "swipe", range = self.dimen } } }
    end
    self:build()
end

function VisionScreen:build()
    local W, H = self.dimen.w, self.dimen.h
    local pad = Screen:scaleBySize(26)
    self.titlebar = TitleBar:new{
        width = W,
        fullscreen = true,
        title = self.title,
        with_bottom_line = true,
        close_callback = function() self:onClose() end,
        show_parent = self,
    }
    -- Every block's button row is one row high; measure it once.
    local probe = ButtonTable:new{ width = W, buttons = { { { text = "Good" } } }, zero_sep = true, show_parent = self }
    local btn_h = probe:getSize().h

    local n = #self.blocks
    local sep_h = Size.line.thick
    -- Browsing has a Previous / Next row under the blocks instead of a grade row in each.
    local nav_h = self.browse and (btn_h + sep_h) or 0
    local block_h = math.floor((H - self.titlebar:getHeight() - nav_h - (n - 1) * sep_h) / n)
    local text_h = math.max(block_h - btn_h - 2 * pad, Screen:scaleBySize(40))
    local face = Font:getFace("x_smallinfofont", self.font_size)

    local group = VerticalGroup:new{ align = "left", self.titlebar }
    self.scrolls, self.button_tables = {}, {}
    for i, b in ipairs(self.blocks) do
        -- The source line: about 60% of the card's type size, grey, one line under the words.
        local from_w, from_h
        if b.from ~= "" then
            from_w = TextWidget:new{
                text = b.from, face = Font:getFace("x_smallinfofont", math.max(14, math.floor(self.font_size * 0.6))),
                max_width = W - 2 * pad, fgcolor = Blitbuffer.COLOR_DARK_GRAY,
            }
            from_h = from_w:getSize().h + Screen:scaleBySize(6)
        end
        -- A browsed card with nothing to reveal, or already revealed, has no row under it: its words get the room.
        local has_row = not self.browse or (b.has_back and not b.revealed)
        local scroll = ScrollTextWidget:new{
            text = b.text, face = face, width = W - 2 * pad,
            height = (has_row and text_h or math.max(block_h - 2 * pad, Screen:scaleBySize(40))) - (from_h or 0), dialog = self,
        }
        -- A stray tap must not turn the page; a swipe does. setTapScrollEnabled is newer than the
        -- KOReader on some readers (v2026.03 has none), where the tap handler is simply replaced.
        if scroll.setTapScrollEnabled then
            scroll:setTapScrollEnabled(false)
        else
            scroll.onTapScrollText = function() return false end
        end
        self.scrolls[i] = scroll

        local bottom
        if self.browse then
            if has_row then
                bottom = ButtonTable:new{
                    width = W, zero_sep = true, show_parent = self,
                    buttons = {{ { text = _("Show answer"), callback = function() self.on_reveal(i) end } }},
                }
            end
        elseif b.graded then
            -- centred in a row as high as the buttons it replaces
            bottom = require("ui/widget/container/centercontainer"):new{
                dimen = Geom:new{ w = W, h = btn_h },
                TextWidget:new{ text = T(_("Graded: %1"), gradeLabel(b.graded)), face = Font:getFace("infofont", 24) },
            }
        elseif b.has_back and not b.revealed then
            bottom = ButtonTable:new{
                width = W, zero_sep = true, show_parent = self,
                buttons = {{ { text = _("Show answer"), callback = function() self.on_reveal(i) end } }},
            }
        else
            local row = {}
            for _i, g in ipairs(GRADES) do
                row[#row + 1] = { text = g.label, callback = function() self.on_grade(i, g.id) end }
            end
            bottom = ButtonTable:new{ width = W, zero_sep = true, show_parent = self, buttons = { row } }
        end
        self.button_tables[i] = bottom or false

        group[#group + 1] = FrameContainer:new{
            bordersize = 0, margin = 0, padding = 0,
            padding_left = pad, padding_right = pad, padding_top = pad, padding_bottom = pad,
            from_w and VerticalGroup:new{ align = "left", scroll, VerticalSpan:new{ width = Screen:scaleBySize(6) }, from_w } or scroll,
        }
        if bottom then group[#group + 1] = bottom end
        if i < n then
            group[#group + 1] = LineWidget:new{ dimen = Geom:new{ w = W, h = sep_h }, background = Blitbuffer.COLOR_BLACK }
        end
    end

    if self.browse then
        group[#group + 1] = LineWidget:new{ dimen = Geom:new{ w = W, h = sep_h }, background = Blitbuffer.COLOR_BLACK }
        self.nav_table = ButtonTable:new{
            width = W, zero_sep = true, show_parent = self,
            buttons = {{
                { text = _("Previous"), enabled = self.can_prev, callback = function() if self.on_prev then self.on_prev() end end },
                { text = _("Next"), enabled = self.can_next, callback = function() if self.on_next then self.on_next() end end },
            }},
        }
        group[#group + 1] = self.nav_table
    end

    self[1] = FrameContainer:new{
        background = Blitbuffer.COLOR_WHITE,
        bordersize = 0, margin = 0, padding = 0, radius = 0,
        width = W, height = H,
        group,
    }
end

-- refresh rebuilds the screen in place and repaints it once.
function VisionScreen:refresh()
    self:build()
    UIManager:setDirty(self, function() return "ui", self.dimen end)
end

function VisionScreen:onShow()
    UIManager:setDirty(self, function() return "ui", self.dimen end)
    return true
end

function VisionScreen:onBrowseNext()
    if self.can_next and self.on_next then self.on_next() end
    return true
end

function VisionScreen:onBrowsePrev()
    if self.can_prev and self.on_prev then self.on_prev() end
    return true
end

-- A swipe left goes on, a swipe right goes back (the page-turn a reader expects).
function VisionScreen:onBrowseSwipe(_arg, ges)
    local dir = ges and ges.direction
    if dir == "west" then return self:onBrowseNext() end
    if dir == "east" then return self:onBrowsePrev() end
    return false
end

function VisionScreen:onClose()
    if self.on_close then self.on_close() end
    return true
end

-- showVisionScreen draws the screen for s.pos, or moves the open screen on to it.
function ZmSync:showVisionScreen(s)
    local blocks = makeBlocks(s)
    s.blocks = blocks
    local title = screenTitle(s, blocks)
    local font_size = FONT_SIZE[#blocks] or FONT_SIZE[MAX_PER_SCREEN]
    local can_prev, can_next = s.pos > 1, s.pos + #blocks <= #s.cards
    if s.screen then
        s.screen.blocks, s.screen.title, s.screen.font_size = blocks, title, font_size
        s.screen.can_prev, s.screen.can_next = can_prev, can_next
        s.screen:refresh()
        return
    end
    s.screen = VisionScreen:new{
        title = title, blocks = blocks, font_size = font_size,
        browse = s.browse or false, can_prev = can_prev, can_next = can_next,
        on_prev = function() self:pageBrowse(s, -1) end,
        on_next = function() self:pageBrowse(s, 1) end,
        on_reveal = function(i)
            local b = s.blocks[i]
            if b and not b.graded then
                b.revealed = true
                b.text = cardText(b.card, true)
                s.screen:refresh()
            end
        end,
        on_grade = function(i, grade) if not s.browse then self:gradeBlock(s, i, grade) end end,
        on_close = function() if s.browse then self:endBrowse(s) else self:endVisionSession(s) end end,
    }
    UIManager:show(s.screen)
end

-- gradeBlock stores the grade and moves on. When every block on the screen is graded, the next
-- screen comes up; after the last, the categories.
function ZmSync:gradeBlock(s, i, grade)
    local b = s.blocks[i]
    if not b or b.graded then return end
    self:bufferGrade(b.card, grade)
    b.graded = grade
    for _i, x in ipairs(s.blocks) do
        if not x.graded then
            s.screen:refresh()
            return
        end
    end
    s.pos = s.pos + #s.blocks
    if s.pos > #s.cards then
        self:endVisionSession(s)
        if not s.on_end then UIManager:show(InfoMessage:new{ text = _("All done"), timeout = 4 }) end
        return
    end
    self:showVisionScreen(s)
end

-- endVisionSession leaves the card screens for the category list, drawn from the stored deck, and
-- sends what is waiting a moment later, once the list is on the screen.
function ZmSync:endVisionSession(s)
    if s.ended then return end
    s.ended = true
    if s.screen then UIManager:close(s.screen) end
    if s.on_end then
        -- The morning procedure: it goes on to its own next step, and the grades go with its sync.
        s.on_end()
        return
    end
    self:showVisionCategories()
    UIManager:scheduleIn(0.5, function()
        if self:flushGrades() > 0 and self._vision_menu then
            local rows = self:categoryRows()
            self._vision_menu:switchItemTable(self:categoryTitle(), rows)
        end
    end)
end


-- ── browsing: the cards of a category, due or not, with no grades ─────────────

-- storedBrowse is the offline copy's cards at or under a category, in the server's order.
function ZmSync:storedBrowse(prefix)
    local deck = self:visionDeck()
    local out = {}
    if not deck or type(deck.browse) ~= "table" then return out end
    for _i, c in ipairs(deck.browse.cards or {}) do
        if pathHas(c.path, prefix or {}) then out[#out + 1] = c end
    end
    return out
end

-- browseCards returns the cards to browse for a category row, and a note when they are not all of them. With
-- no cards it returns nil and either the reason the server could not be read or, third, true when the copy has
-- none of the category and there is no network to read it from.
-- The copy on the reader is used when it holds the whole category (it always does when the library fits
-- BROWSE_KEEP); otherwise the server is read, and with no network the copy's share is shown, with a note.
function ZmSync:browseCards(item)
    local want = tonumber(item.count) or 0
    local have = self:storedBrowse(item.path)
    if #have >= want then return have end
    if not networkDown() and self:isPaired() then
        local cards, total = self:fetchCards(item.at or "", BROWSE_LIVE_MAX)
        if cards then
            if #cards < total then
                return cards, T(_("Showing the first %1 of %2 cards."), tostring(#cards), tostring(total))
            end
            return cards
        end
        if #have == 0 then return nil, total or _("no reply") end -- total is the reason when cards is nil
    end
    if #have == 0 then return nil, nil, true end
    return have, T(_("Offline: %1 of %2 cards are kept on this reader."), tostring(#have), tostring(want))
end

function ZmSync:startBrowse(menu, item)
    local cards, note, not_kept = self:browseCards(item)
    if not cards then
        local name = item.name or _("All")
        if not_kept then
            UIManager:show(InfoMessage:new{ text = T(_("The cards in %1 are not kept on this reader. Connect to browse them."), name) })
        else
            UIManager:show(InfoMessage:new{ text = T(_("Could not open %1: %2"), name, note or _("no reply")) })
        end
        return
    end
    if #cards == 0 then
        UIManager:show(InfoMessage:new{ text = T(_("No cards in %1."), item.name or _("All")) })
        return
    end
    if menu then UIManager:close(menu) end
    local s = { cards = cards, pos = 1, per = self:visionPerScreen(), name = item.name, browse = true }
    self:showVisionScreen(s)
    if note then UIManager:show(InfoMessage:new{ text = note, timeout = 4 }) end
end

-- pageBrowse moves a browse screen forward (1) or back (-1) by one screen of cards.
function ZmSync:pageBrowse(s, dir)
    if s.ended then return end
    local per = s.per
    local pos = s.pos + dir * per
    if pos < 1 or pos > #s.cards then return end
    s.pos = pos
    self:showVisionScreen(s)
end

-- endBrowse leaves a browse screen for the category list. Nothing is sent: browsing is reading.
function ZmSync:endBrowse(s)
    if s.ended then return end
    s.ended = true
    if s.screen then UIManager:close(s.screen) end
    self:showVisionCategories()
end

end
