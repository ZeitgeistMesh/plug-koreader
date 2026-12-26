package.path = (os.getenv("LUATEST_DIR") or ".") .. "/?.lua;" .. package.path
local W = require("stubs")
local TMP = os.getenv("TEST_TMP")

local function at(h, m, day) return os.time({ year = 2027, month = 3, day = day or 1, hour = h, min = m or 0, sec = 0 }) end

local function packet(over)
    local p = { ok = true, enabled = true, window_start = "06:00", window_end = "11:00", vision_minutes = 10,
        vision_choices = { 5, 10, 15 }, days = {
            { date = "2027-03-01", read_minutes = 25, next = { habit_id = "h1", name = "Round the park", time = "08:25", minutes = 30 } },
            { date = "2027-03-02", read_minutes = 25, next = { habit_id = "h2", name = "Tidy the desk" } },
        } }
    for k, v in pairs(over or {}) do p[k] = v end
    return p
end

local function cards(n)
    local out = {}
    for i = 1, n do out[i] = { id = "TEST:" .. i, front = "TEST card " .. i, back = "", path = {} } end
    return out
end

local graded = {}
local function server(over)
    local p = over or packet()
    return function(method, path, body)
        if path == "/api/ingest" then return 200, { ok = true, high_water = 1 } end
        if path == "/api/morning" then return 200, p end
        if path:match("^/api/vision/tree") then return 200, { ok = true, nodes = {}, count = 0 } end
        if path:match("^/api/vision/due") then return 200, { ok = true, cards = cards(3) } end
        if path:match("^/api/vision/cards") then return 200, { ok = true, cards = {}, total = 0 } end
        if path == "/api/vision/grade" then graded[#graded + 1] = body return 200, { ok = true } end
        return 404, { message = "no" }
    end
end

local DECK, PACKET, STATE = TMP .. "/zmsync_deck.lua", TMP .. "/zmsync_morning_packet.lua", TMP .. "/zmsync_morning_state.lua"

-- a reader paired and synced yesterday evening: the packet and a deck of n cards are on it
local function prepared(clock, n, p, opts)
    W.reset(clock)
    graded = {}
    W.boot()
    W.plugin.settings:saveSetting("token", "t")
    W.plugin.settings:flush()
    local store = require("zmsync_store")
    store.save(PACKET, p or packet())
    store.save(DECK, { deck = { cards = cards(n or 3), nodes = {}, count = n or 3 } })
    W.opened = {}
    return W.boot(opts)
end

local function state() return require("zmsync_store").load(STATE) or {} end

local function grade_all()
    for _ = 1, 20 do
        local v = W.screen("zmsync_vision_screen")
        if not v then return end
        v.on_grade(1, "good")
    end
end

local tests = {}
local function test(name, fn) tests[#tests + 1] = { name = name, fn = fn } end
local function eq(got, want, what)
    if got ~= want then error((what or "") .. ": got " .. tostring(got) .. ", want " .. tostring(want), 2) end
end
local function has(text, part)
    if not tostring(text):find(part, 1, true) then error("missing " .. part .. " in " .. tostring(text), 2) end
end

-- to the next card: read, then skip the cards
local function to_next()
    W.run(25 * 60)
    W.button("Skip the cards").callback()
end

test("off until switched on, and off from the menu", function()
    prepared(at(7), 3, packet({ enabled = false }))
    eq(state().step, nil, "step")
    prepared(at(7))
    W.plugin:morningStop()
    eq(state().step, "done", "stopped")
    prepared(at(5))
    W.plugin.settings:saveSetting("morning_off", true)
    W.clock = at(7)
    W.plugin:onResume()
    eq(state().step, nil, "switched off on the reader")
end)

test("only in the morning", function()
    prepared(at(5, 59))
    eq(state().step, nil, "before")
    W.clock = at(11)
    W.plugin:onResume()
    eq(state().step, nil, "after")
    W.clock = at(10, 59)
    W.plugin:onResume()
    eq(state().step, "read")
    eq(W.opened[1], TMP .. "/book.epub", "the current book is opened")
end)

test("opening twice resumes and never restarts; once per morning", function()
    prepared(at(7))
    local deadline = state().deadline
    W.run(600)
    W.plugin:onResume()
    W.plugin:onReaderReady()
    W.plugin:onResume()
    eq(state().deadline, deadline, "deadline")
    W.plugin:morningStop()
    W.plugin:onResume()
    eq(state().step, "done")
    W.clock = at(7, 0, 2)
    W.plugin:onResume()
    eq(state().step, "read", "the next morning")
end)

test("the whole morning with a network", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 5
    W.run(25 * 60 - 1)
    eq(W.morning(), nil, "nothing before the time")
    W.run(1)
    has(W.morning().title, "Time for your vision cards")
    eq(W.morning().buttons[1][2].text, "10 min (usual)")
    W.button("5 min").callback()
    eq(state().step, "cards")
    grade_all()
    eq(#W.requests, 0, "no request before the end")
    eq(W.morning().title, "Next: Round the park")
    has(W.morning().detail, "08:25")
    has(W.morning().detail, "30 min")
    W.run(1)
    W.run(20)
    has(W.morning().status, "Synced.")
    eq(#graded, 3, "grades sent once each")
    eq(W.plugin:pendingGrades(), 0)
    eq(W.net.wifi, false, "wifi off again")
    eq(G_reader_settings:readSetting("wifi_was_on"), false, "and not restored after sleep")
    eq(W.UI.suspends, 1, "asleep")
    eq(W.asleep.drawn, nil, "nothing is drawn over the card")
    eq(W.asleep.mode, true, "but the reader knows it is asleep")
    eq(W.asleep.type, "cover", "the setting is never changed")
    eq(W.asleep.message, true)
    eq(W.asleep.top, W.morning())
    eq(W.morning().status, "Synced.", "no countdown left on the sleeping screen")
    W.UI:suspend()
    eq(W.asleep.drawn, "cover", "the next sleep has the reader's own screen")
    W.UI.suspends = 1
    eq(W.UI.prevented, 0, "standby released")
    local n = #W.requests
    W.plugin:onResume()
    W.run(3600)
    eq(#W.requests, n, "nothing more on the next open")
    eq(W.UI.suspends, 1)
end)

local function drawn(w, kind, seen)
    seen = seen or {}
    if type(w) ~= "table" or seen[w] then return false end
    seen[w] = true
    if w.kind == kind then return true end
    for _, child in ipairs(w) do
        if drawn(child, kind, seen) then return true end
    end
    return false
end

test("the sleeping card has no buttons, and they are back on waking", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    W.run(25 * 60)
    W.button("Skip the cards").callback()
    W.run(20)
    eq(W.UI.suspends, 1)
    local s = W.morning()
    eq(drawn(s[1], "buttons"), false, "asleep")
    eq(s.title, "Next: Round the park")
    has(s.detail, "08:25")
    eq(s.status, "Synced.")
    W.device.screen_saver_mode = false
    W.plugin:onResume()
    eq(drawn(W.morning()[1], "buttons"), true, "awake")
end)

test("a sleeping card says nothing but the next line, its time and the sync", function()
    prepared(at(7), 0)
    W.server = server()
    W.net.comes_up_after = 2
    W.run(25 * 60)
    W.button("5 min").callback()
    has(W.morning().detail, "cards")
    W.run(20)
    local words = {}
    local function walk(w)
        if type(w) ~= "table" then return end
        if w.kind == "textbox" then words[#words + 1] = w.text end
        for _, child in ipairs(w) do walk(child) end
    end
    walk(W.morning()[1])
    eq(table.concat(words, " | "), "Next: Round the park | 08:25 · 30 min | Synced.")
end)

test("a sleep that does not happen gives the buttons back", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    W.UI.suspend = function(self) self.suspends = self.suspends + 1 end
    to_next()
    W.run(20)
    W.run(60)
    eq(drawn(W.morning()[1], "buttons"), true)
end)

test("no network: everything waits, and it still sleeps", function()
    prepared(at(7))
    W.run(25 * 60)
    W.button("10 min (usual)").callback()
    grade_all()
    W.run(59)
    eq(W.UI.suspends, 0)
    W.run(30)
    has(W.morning().status, "Not synced")
    eq(W.UI.suspends, 1)
    eq(W.plugin:pendingGrades(), 3, "grades kept")
    eq(W.net.wifi, false)
    eq(W.UI.prevented, 0)
    -- they go when a network comes, once
    W.server = server()
    W.net.wifi, W.net.connected = true, true
    W.plugin:onNetworkConnected()
    eq(W.plugin:pendingGrades(), 0)
    eq(#graded, 3)
end)

test("wifi already on is left on", function()
    prepared(at(7))
    W.server = server()
    W.net.wifi, W.net.connected = true, true
    to_next()
    W.run(30)
    eq(W.net.disables, 0)
    eq(W.net.enables, 0)
    eq(W.UI.suspends, 1)
end)

test("a touch keeps it awake, but the tap that opened the card does not", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    to_next()
    W.touch() -- the same tap
    W.run(8)
    has(W.morning().status, "Sleeping in")
    W.touch()
    has(W.morning().status, "Staying awake")
    W.run(600)
    eq(W.UI.suspends, 0)
end)

test("a touch during the sync keeps it awake", function()
    prepared(at(7))
    to_next()
    W.run(5)
    W.touch()
    W.run(600)
    eq(W.UI.suspends, 0)
    eq(W.net.wifi, false)
    W.button("Back to the book").callback()
    eq(W.morning(), nil)
end)

test("the timebox ends the cards", function()
    prepared(at(7))
    W.run(25 * 60)
    W.button("5 min").callback()
    W.screen("zmsync_vision_screen").on_grade(1, "good")
    W.run(5 * 60)
    eq(W.screen("zmsync_vision_screen"), nil, "cards closed")
    eq(W.morning().title, "Next: Round the park")
    eq(W.plugin:pendingGrades(), 1)
end)

test("closing the cards goes on to what is next", function()
    prepared(at(7))
    W.run(25 * 60)
    W.button("5 min").callback()
    W.screen("zmsync_vision_screen").on_close()
    eq(W.morning().title, "Next: Round the park")
end)

test("no cards due", function()
    prepared(at(7), 0)
    W.run(25 * 60)
    W.button("5 min").callback()
    has(W.morning().detail, "No cards are due")
end)

test("every step has a way out", function()
    prepared(at(7))
    W.run(25 * 60)
    W.button("Stop for today").callback()
    eq(W.morning(), nil)
    eq(state().step, "done")
    prepared(at(7))
    W.run(25 * 60)
    W.morning():onClose()
    eq(state().step, "done", "the back key stops it")
end)

test("asleep during the reading: the time counts on the clock", function()
    prepared(at(7))
    W.run(300)
    W.plugin:onSuspend()
    W.clock = at(7, 40) -- timers do not run while asleep
    W.plugin:onResume()
    has(W.morning().title, "Time for your vision cards")
end)

test("asleep in the middle of the sync: waking syncs again", function()
    prepared(at(7))
    W.server = server()
    to_next()
    W.run(5)
    eq(W.UI.prevented, 1)
    W.plugin:onSuspend()
    eq(W.UI.prevented, 0)
    eq(G_reader_settings:readSetting("wifi_was_on"), false)
    W.net.comes_up_after = 2
    W.run(1)
    W.plugin:onResume()
    W.run(30)
    has(W.morning().status, "Synced.")
end)

test("a morning left unfinished is let go after it", function()
    prepared(at(7))
    W.plugin:onSuspend()
    W.clock = at(14)
    W.plugin:onResume()
    eq(state().step, "done")
    eq(W.morning(), nil)
end)

test("power lost while waiting to sync: the next start finishes it", function()
    prepared(at(7))
    to_next()
    W.boot()
    eq(W.morning().title, "Next: Round the park")
    W.run(100)
    eq(state().step, "done")
end)

test("power lost during the sync: the next start puts wifi back", function()
    prepared(at(5))
    local store = require("zmsync_store")
    store.save(STATE, { date = "2027-03-01", step = "done", wifi = { was_on = false, was_flag = false } })
    G_reader_settings:makeTrue("wifi_was_on")
    W.net.wifi = true
    W.boot()
    eq(G_reader_settings:readSetting("wifi_was_on"), false)
    eq(W.net.wifi, false)
end)

test("staying awake leaves the next sleep alone", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    to_next()
    W.run(8)
    W.touch()
    W.UI:suspend()
    eq(W.asleep.drawn, "cover")
end)

test("the reading is saved and sent before the grades", function()
    prepared(at(7), 3, nil, { document = {} })
    W.server = server()
    W.net.comes_up_after = 2
    local order = {}
    W.plugin.ui.saveSettings = function() order[#order + 1] = "save" end
    W.plugin.collect = function() order[#order + 1] = "read" return {}, "s" end
    W.run(25 * 60)
    W.button("5 min").callback()
    grade_all()
    W.run(30)
    eq(order[1], "save", "statistics written first")
    eq(order[2], "read")
    local paths = {}
    for _, r in ipairs(W.requests) do
        if r.path == "/api/ingest" or r.path == "/api/vision/grade" then paths[#paths + 1] = r.path end
    end
    eq(paths[1], "/api/ingest")
    eq(paths[2], "/api/vision/grade")
    eq(#graded, 3)
end)

test("the reading refused: the grades wait with it", function()
    prepared(at(7))
    local good = server()
    W.server = function(method, path, body)
        if path == "/api/ingest" then return 502, { message = "no" } end
        return good(method, path, body)
    end
    W.net.wifi, W.net.connected = true, true
    W.run(25 * 60)
    W.button("5 min").callback()
    grade_all()
    W.run(30)
    eq(#graded, 0)
    eq(W.plugin:pendingGrades(), 3)
    eq(W.UI.suspends, 1, "and it still sleeps")
end)

test("a wrong clock starts nothing", function()
    prepared(os.time({ year = 2000, month = 1, day = 1, hour = 7, min = 0, sec = 0 }))
    eq(state().step, nil)
end)

test("a clock set back gives the step its length again, not for ever", function()
    prepared(at(9))
    W.clock = at(8)
    W.plugin:onResume()
    eq(state().deadline, at(8, 25))
    W.run(25 * 60)
    has(W.morning().title, "Time for your vision cards")
end)

test("an old packet names nothing", function()
    prepared(at(7, 0, 9))
    to_next()
    has(W.morning().detail, "not on this reader")
end)

test("an error ends it quietly and leaves the book", function()
    prepared(at(7))
    W.plugin.deckCards = function() error("boom") end
    W.run(25 * 60)
    eq(W.morning(), nil)
    eq(state().step, "done")
    eq(W.UI.prevented, 0)
    eq(#W.warnings > 0, true)
end)

test("an error in the sync puts wifi back", function()
    prepared(at(7))
    W.net.comes_up_after = 2
    W.plugin.syncNow = function() error("boom") end
    to_next()
    W.run(30)
    eq(W.net.wifi, false)
    eq(W.UI.prevented, 0)
    eq(W.morning(), nil)
    eq(W.ZmSync.morning_busy, false)
end)

test("a full disk leaves the old file whole", function()
    prepared(at(7))
    local store = require("zmsync_store")
    W.disk_full = true
    eq((store.save(PACKET, { enabled = false })), false)
    W.disk_full = false
    eq(store.load(PACKET).enabled, true)
    eq(io.open(PACKET .. ".new", "rb"), nil, "no part file left")
    W.disk_full = true
    W.plugin:bufferGrade({ id = "TEST:1" }, "good")
    W.disk_full = false
    W.boot()
    eq(W.plugin:pendingGrades(), 0, "the old queue, whole")
    eq(W.plugin:isPaired(), true)
end)

test("a grade whose reply was lost is sent again and dropped once accepted", function()
    prepared(at(5))
    W.plugin:bufferGrade({ id = "TEST:1" }, "good")
    W.net.wifi, W.net.connected = true, true
    local n = 0
    W.server = function(_, path)
        n = n + 1
        if n == 1 then return nil end
        return 200, { ok = true, duplicate = true }
    end
    eq(W.plugin:flushGrades(), 0)
    eq(W.plugin:pendingGrades(), 1)
    eq(W.plugin:flushGrades(), 1)
    eq(W.plugin:pendingGrades(), 0)
end)

test("the sync keeps tomorrow's packet and cards", function()
    prepared(at(5))
    W.server = server(packet({ window_end = "09:30" }))
    W.net.wifi, W.net.connected = true, true
    eq(W.plugin:syncNow(false), true)
    eq(require("zmsync_store").load(PACKET).window_end, "09:30")
    local paths = {}
    for _, r in ipairs(W.requests) do paths[#paths + 1] = r.path end
    has(table.concat(paths, " "), "/api/vision/due")
    -- a server that cannot build one leaves the one held
    W.server = function(_, path)
        if path == "/api/ingest" then return 200, { ok = true } end
        return 502, { ok = false, message = "Habits did not answer" }
    end
    W.plugin:syncNow(false)
    eq(require("zmsync_store").load(PACKET).window_end, "09:30")
end)

local function dialog()
    for i = #W.ui, 1, -1 do if W.ui[i].kind == "confirm" then return W.ui[i] end end
end

test("the buttons and the back key keep it awake at once", function()
    for _, way in ipairs({ "Back to the book", "Stay awake", "back key" }) do
        prepared(at(7))
        W.server = server()
        W.net.comes_up_after = 4
        to_next()
        if way == "back key" then W.morning():onClose() else W.button(way).callback() end
        W.run(120)
        eq(W.UI.suspends, 0, way)
        eq(W.net.wifi, false, way)
    end
end)

local function another_book()
    W.plugin = W.ZmSync:new{ ui = { menu = { registerToMainMenu = function() end }, document = true, saveSettings = function() end } }
    W.run(0)
end

test("another book opened while wifi comes up starts nothing over", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 20
    to_next()
    W.run(5)
    W.button("Back to the book").callback()
    another_book()
    eq(W.morning(), nil, "the card does not come back")
    W.run(200)
    eq(W.net.wifi, false, "wifi off again")
    eq(G_reader_settings:readSetting("wifi_was_on"), false)
    eq(W.UI.prevented, 0, "standby released")
    eq(W.UI.suspends, 0)
end)

test("a morning left at next expires like the others", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 20
    to_next()
    W.run(5)
    W.plugin:onSuspend()
    W.clock = at(21)
    W.plugin:onResume()
    eq(W.morning(), nil, "the book, not the card")
    W.run(200)
    eq(W.UI.suspends, 0)
    eq(state().step, "done")
end)

test("waking late, or another day, does not show yesterday's card", function()
    for _, when in ipairs({ at(21), at(7, 0, 2) }) do
        prepared(at(7))
        W.server = server()
        W.net.comes_up_after = 2
        to_next()
        W.run(30)
        eq(W.UI.suspends, 1)
        eq(W.morning() ~= nil, true)
        W.clock = when
        W.plugin:onResume()
        eq(W.morning(), nil)
    end
end)

test("a state that cannot be saved starts nothing and leaves wifi alone", function()
    prepared(at(5))
    W.disk_full = true
    W.clock = at(7)
    W.plugin:onResume()
    eq(#W.opened, 0)
    eq(W.top(), nil, "no greeting")
    W.run(3600)
    eq(W.morning(), nil)
    W.disk_full = false
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    to_next()
    W.disk_full = true
    W.run(120)
    eq(W.net.enables, 0, "wifi never touched")
    eq(W.UI.prevented, 0)
end)

test("wifi's setting is on disk before the note of it is dropped", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    local noted
    to_next()
    W.run(1)
    G_reader_settings.on_flush = function() noted = state().wifi ~= nil end
    W.run(30)
    eq(noted, true)
end)

test("a sleep that does not happen leaves the next one alone", function()
    prepared(at(7))
    W.server = server()
    W.net.comes_up_after = 2
    W.UI.suspend = function(self) self.suspends = self.suspends + 1 end -- does nothing
    to_next()
    W.run(20)
    eq(W.UI.suspends, 1)
    W.run(60)
    W.saver:setup()
    W.saver:show()
    eq(W.saver.drawn, "cover")
end)

test("a failed sync on connecting keeps the grades", function()
    prepared(at(5))
    W.plugin:bufferGrade({ id = "TEST:1" }, "good")
    local good = server()
    W.server = function(m, path, body)
        if path == "/api/ingest" then return 502, { message = "no" } end
        return good(m, path, body)
    end
    W.net.wifi, W.net.connected = true, true
    W.plugin:onNetworkConnected()
    eq(#graded, 0)
    eq(W.plugin:pendingGrades(), 1)
end)

test("stopping before anything started leaves the morning to come", function()
    prepared(at(5))
    W.plugin:morningStop()
    W.clock = at(7)
    W.plugin:onResume()
    eq(state().step, "read")
end)

test("pairing again asks before unsent grades are dropped, and forgets the old account", function()
    prepared(at(5))
    W.plugin:bufferGrade({ id = "TEST:1" }, "good")
    W.plugin:showPairDialog()
    local ask = dialog()
    eq(ask ~= nil, true, "asked")
    has(ask.text, "1")
    eq(W.plugin:pendingGrades(), 1, "nothing dropped by asking")
    W.net.wifi, W.net.connected = true, true
    local good = server(packet({ enabled = false }))
    W.server = function(m, path, body)
        if path == "/api/pair" then return 200, { ok = true, token = "new" } end
        if path == "/api/morning" then return 502, { ok = false } end
        return good(m, path, body)
    end
    W.plugin:pair("ABC123")
    eq(#graded, 0, "the old account's grades never go with the new token")
    eq(W.plugin:pendingGrades(), 0)
    local store = require("zmsync_store")
    eq(store.load(PACKET), nil, "old packet")
    eq(store.load(STATE), nil, "old state")
    eq(#W.plugin:deckCards({}), 0, "old cards")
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
