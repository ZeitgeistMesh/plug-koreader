--[[
zmsync_morning — the morning procedure: read, review cards in a timebox, be told what comes next,
sync, sleep.

Installed into the ZmSync plugin by zmsync_core:  require("zmsync_morning")(ZmSync)

NOTHING HERE NEEDS THE NETWORK UNTIL THE END. The server prepares a small "morning packet" the
evening before (GET /api/morning) and the Vision deck is the one the card screens already keep.

THE STEPS, and the way out of each:
  read    the book, with no countdown on screen. Way out: the Zeitgeist menu.
  notice  "Time for your cards": pick how long, skip them, or stop for today.
  cards   the ordinary Vision card screen, closed by its own close button or when the time is up.
  next    what comes next on the list. The sync runs behind it, then the reader sleeps. Any touch
          keeps it awake.
  done    nothing more until tomorrow.

ONE FAILURE MUST NEVER KEEP ANYBODY OUT OF THE BOOK: every entry point is guarded, and an error
ends the procedure quietly, putting back anything it changed.

THE SLEEP SCREEN SETTING IS NEVER CHANGED. To keep the "next" card on the screen while asleep,
KOReader's Screensaver:show is wrapped, in memory, for that one sleep only, to leave the screen as
it is. Nothing is written, so there is nothing to put back: a power cut, or the plugin being
switched off or removed, leaves the reader's own sleep screen as it was.

WIFI is turned off again only if this turned it on, which is written down BEFORE it is changed.

READING ALREADY DONE today counts. It is what KOReader's statistics hold for all books since local
midnight (read only), after asking the open book's statistics to write what they keep in memory.
KOReader counts the time when a page is turned and caps it per page, so the page on the screen and
long stays on one page are under-counted. So the statistics only ever shorten the reading asked
for: on waking with the goal met the cards come at once, and a deadline is never moved later. If
they cannot be read, the full time is asked for.

TIME. Deadlines are wall-clock times, because KOReader's timers stop while the reader sleeps. The
hours of the morning and the date are the reader's own clock and time zone: a reader set to the
wrong zone starts at the wrong hour, and a clock that reads before 2026 starts nothing.
]]

local Blitbuffer = require("ffi/blitbuffer")
local ButtonTable = require("ui/widget/buttontable")
local DataStorage = require("datastorage")
local Device = require("device")
local Font = require("ui/font")
local FrameContainer = require("ui/widget/container/framecontainer")
local CenterContainer = require("ui/widget/container/centercontainer")
local Geom = require("ui/geometry")
local InfoMessage = require("ui/widget/infomessage")
local InputContainer = require("ui/widget/container/inputcontainer")
local TextBoxWidget = require("ui/widget/textboxwidget")
local UIManager = require("ui/uimanager")
local VerticalGroup = require("ui/widget/verticalgroup")
local VerticalSpan = require("ui/widget/verticalspan")
local logger = require("logger")
local store = require("zmsync_store")
local _ = require("gettext")
local T = require("ffi/util").template

local Screen = Device.screen

local PACKET_FILE = DataStorage:getSettingsDir() .. "/zmsync_morning_packet.lua"
local STATE_FILE = DataStorage:getSettingsDir() .. "/zmsync_morning_state.lua"

local DEFAULT_READ_MINUTES = 20
local DEFAULT_VISION_MINUTES = 10
local DEFAULT_CHOICES = { 5, 10, 15 }
local WIFI_WAIT = 60        -- seconds to wait for a connection before giving up
local WIFI_POLL = 2
local SLEEP_DELAY = 10      -- seconds between the sync ending and sleep, to touch and stay awake
local TAP_GRACE = 2         -- the tap that opened the card must not count as a touch elsewhere on it
local SLEEP_WRAP_LIFE = 30  -- a sleep that has not happened by now is not going to
local ABANDON_AFTER = 2 * 3600 -- past the end of the morning, an unfinished procedure is let go
local CLOCK_SANE_YEAR = 2026

local ACTIVE = { read = true, notice = true, cards = true, next = true }

return function(ZmSync)

-- Module-wide, because KOReader makes a new plugin instance for the file manager and for every book,
-- while the procedure runs across them.
local cur        -- the newest instance
local screen     -- the notice or next card on screen
local session    -- the card session
local flow       -- the sync-and-sleep in progress
local unsaved      -- the day the state could not be written: nothing more starts by itself that day
local tick, showNext, finishCards, resume, wakeCardIfAwake

-- ── files ────────────────────────────────────────────────────────────────────

function ZmSync:morningPacket()
    return store.load(PACKET_FILE)
end

local function loadState()
    return store.load(STATE_FILE) or {}
end

local function saveState(st)
    local ok = store.save(STATE_FILE, st)
    if not ok then unsaved = os.date("%Y-%m-%d") end
    return ok
end

-- morningForget drops what was kept for the account this reader was paired with.
function ZmSync:morningForget()
    os.remove(PACKET_FILE)
    os.remove(STATE_FILE)
end

-- fetchMorningPacket keeps the server's packet. A server that could not build one says so, and the
-- packet already held stays.
function ZmSync:fetchMorningPacket()
    local ok, res = self:get("/api/morning", self:token())
    if not ok or res.ok ~= true then return false end
    return (store.save(PACKET_FILE, res))
end

-- morningPrepare runs after a successful sync: the packet, and with the procedure on, the card deck
-- it will need tomorrow with no network.
function ZmSync:morningPrepare()
    local ok, err = pcall(function()
        self:fetchMorningPacket()
        local p = self:morningPacket()
        if p and p.enabled then
            self:flushGrades()
            self:refreshDeck()
        end
    end)
    if not ok then logger.warn("zmsync morning: prepare:", err) end
end

-- ── small helpers ────────────────────────────────────────────────────────────

local function now() return os.time() end
local function today() return os.date("%Y-%m-%d", now()) end
local function hm() return os.date("%H:%M", now()) end
local function clockSane() return tonumber(os.date("%Y", now())) >= CLOCK_SANE_YEAR end

local function epochToday(clock)
    local h, m = tostring(clock or ""):match("^(%d+):(%d+)$")
    if not h then return nil end
    local t = os.date("*t", now())
    t.hour, t.min, t.sec = tonumber(h), tonumber(m), 0
    return os.time(t)
end

local function dayOf(p)
    local days = type(p) == "table" and type(p.days) == "table" and p.days or {}
    local d = today()
    for _i, x in ipairs(days) do
        if x.date == d then return x end
    end
    -- A packet older than its days: the lengths still hold, but nothing is named as next.
    local last = days[#days]
    return { read_minutes = last and last.read_minutes }
end

function ZmSync:morningEnabled()
    local p = self:morningPacket()
    return self:isPaired() and p ~= nil and p.enabled == true and not self.settings:isTrue("morning_off")
end

-- ── putting things back ──────────────────────────────────────────────────────

-- The replaced Screensaver.show, while the next sleep is to keep the card.
local ownShow

local function letSleepScreenBe()
    if ownShow then
        UIManager:unschedule(letSleepScreenBe)
        require("ui/screensaver").show = ownShow
        ownShow = nil
    end
end

-- keepCardWhileAsleep makes the next sleep, and only that one, leave the screen as it is. show() still
-- runs (it is what tells the reader it is asleep, so the power button wakes it); only what it was
-- told to draw, held in memory since setup(), is set aside.
local function keepCardWhileAsleep()
    letSleepScreenBe()
    local saver = require("ui/screensaver")
    local show = saver.show
    ownShow = show
    saver.show = function(self, ...)
        letSleepScreenBe()
        self.screensaver_type, self.show_message, self.overlay_message = "disable", false, nil
        return show(self, ...)
    end
    UIManager:scheduleIn(SLEEP_WRAP_LIFE, letSleepScreenBe)
end

local function network()
    return require("ui/network/manager")
end

local function restoreWifi(st)
    local w = st.wifi
    if not w then return end
    local net = network()
    if not w.was_on then
        -- interactive = true also forgets that wifi was on, so it is not restored after sleep.
        pcall(function() net:disableWifi(nil, true) end)
    end
    if w.was_flag then
        G_reader_settings:makeTrue("wifi_was_on")
    else
        G_reader_settings:makeFalse("wifi_was_on")
    end
    -- On disk before the note of it is dropped: a power cut between the two puts it back again.
    G_reader_settings:flush()
    st.wifi = nil
    saveState(st)
end

-- ── screens ──────────────────────────────────────────────────────────────────

local MorningScreen = InputContainer:extend{
    name = "zmsync_morning_screen",
    covers_fullscreen = true,
    title = "",
    detail = "",
    status = "",
    buttons = nil, -- rows of ButtonTable buttons
    on_touch = nil,
    on_back = nil,
    asleep = nil, -- the words to show while the reader sleeps, when buttons could not work
}

function MorningScreen:init()
    self.dimen = Geom:new{ x = 0, y = 0, w = Screen:getWidth(), h = Screen:getHeight() }
    if Device:hasKeys() then
        self.key_events = { Close = { { Device.input.group.Back } } }
    end
    self:build()
end

function MorningScreen:build()
    local W, H = self.dimen.w, self.dimen.h
    local pad = Screen:scaleBySize(30)
    local function text(str, size, bold)
        return TextBoxWidget:new{ text = str, width = W - 2 * pad, alignment = "center",
            face = Font:getFace(bold and "tfont" or "infofont", size) }
    end
    local buttons = not self.asleep
        and ButtonTable:new{ width = W - 2 * pad, buttons = self.buttons or {}, zero_sep = true, show_parent = self }
    local words = VerticalGroup:new{ align = "center", text(self.title, 30, true) }
    local detail = self.asleep and self.asleep.detail or self.detail
    if detail ~= "" then
        words[#words + 1] = VerticalSpan:new{ width = pad }
        words[#words + 1] = text(detail, 24)
    end
    if self.status ~= "" then
        words[#words + 1] = VerticalSpan:new{ width = 2 * pad }
        words[#words + 1] = text(self.status, 18)
    end
    local body_h = buttons and H - buttons:getSize().h - pad or H
    local column = VerticalGroup:new{
        align = "center",
        CenterContainer:new{ dimen = Geom:new{ w = W, h = body_h }, words },
    }
    if buttons then
        column[#column + 1] = CenterContainer:new{ dimen = Geom:new{ w = W, h = buttons:getSize().h }, buttons }
    end
    self[1] = FrameContainer:new{
        background = Blitbuffer.COLOR_WHITE, bordersize = 0, margin = 0, padding = 0, width = W, height = H,
        column,
    }
end

function MorningScreen:onShow()
    UIManager:setDirty(self, function() return "ui", self.dimen end)
    return true
end

function MorningScreen:refresh()
    self:build()
    UIManager:setDirty(self, function() return "ui", self.dimen end)
end

function MorningScreen:onInputEvent()
    if self.on_touch then self.on_touch() end
end

function MorningScreen:onClose()
    if self.on_back then self.on_back() end
    return true
end

local function closeScreen()
    letSleepScreenBe()
    if screen then
        local s = screen
        screen = nil
        UIManager:close(s)
    end
end

-- ── guard ────────────────────────────────────────────────────────────────────

local function unschedule()
    UIManager:unschedule(tick)
    if flow then
        UIManager:unschedule(flow.sync)
        UIManager:unschedule(flow.poll)
        UIManager:unschedule(flow.sleep)
    end
    UIManager:unschedule(wakeCardIfAwake)
end

-- dropFlow lets go of a sync that has not ended: standby, the busy mark and the flow itself.
local function dropFlow()
    pcall(unschedule)
    if flow and flow.held then
        flow.held = false
        pcall(function() UIManager:allowStandby() end)
    end
    flow = nil
    ZmSync.morning_busy = false
end

-- finish ends today's procedure. Each part is tried on its own: one that fails must not keep the rest.
-- A morning that had not started is left to come, unless failed says that starting it is what failed.
local function finish(failed)
    dropFlow()
    pcall(closeScreen)
    if session and not session.ended then
        session.on_end = function() end
        pcall(function() cur:endVisionSession(session) end)
    end
    session = nil
    local st = loadState()
    if failed or (st.date == today() and st.step) then st.date, st.step = today(), "done" end
    pcall(restoreWifi, st)
    saveState(st)
end

local function guard(fn)
    return function(...)
        local ok, err = pcall(fn, ...)
        if not ok then
            logger.warn("zmsync morning:", err)
            pcall(finish, true)
        end
    end
end

-- ── the steps ────────────────────────────────────────────────────────────────

local function schedule(st)
    UIManager:unschedule(tick)
    UIManager:scheduleIn(math.max(0, (st.deadline or now()) - now()), tick)
end

local function openBook()
    local ui = cur and cur.ui
    if not ui or ui.document then return end
    local last = G_reader_settings:readSetting("lastfile")
    local lfs = require("libs/libkoreader-lfs")
    if last and lfs.attributes(last, "mode") == "file" then
        require("apps/reader/readerui"):showReader(last)
    end
end

-- readSeconds is today's reading so far, or nil. Nothing here may end the procedure.
local function readSeconds()
    pcall(function()
        local stats = cur.ui and cur.ui.statistics
        if stats and type(stats.insertDB) == "function" then stats:insertDB() end
    end)
    local ok, secs = pcall(function() return cur:readToday() end)
    if ok and type(secs) == "number" then return secs end
    return nil
end

-- goalMet: less than a minute of the goal is left, and at least a minute was read.
local function goalMet(goal, secs)
    return secs ~= nil and secs >= 60 and goal - secs < 60
end

local function readWords(n)
    return n == 1 and _("You have read 1 minute today.") or T(_("You have read %1 minutes today."), tostring(n))
end

-- startRead asks for the reading: all of it, or the rest when some of minutes was already read.
local function startRead(st, minutes, secs)
    local read = secs and math.floor(secs / 60) or 0
    local ask = read > 0 and math.ceil((minutes * 60 - secs) / 60) or minutes
    st.step, st.len, st.goal, st.read = "read", ask * 60, minutes * 60, nil
    st.started, st.deadline = now(), now() + st.len
    if not saveState(st) then return false end
    schedule(st)
    openBook()
    local greeting
    if read > 0 then
        greeting = _("Good morning.") .. " " .. readWords(read) .. " "
            .. T(_("Read for %1 more; your cards come after."), tostring(ask))
    else
        greeting = minutes == 1 and _("Good morning. Read for 1 minute; your cards come after.")
            or T(_("Good morning. Read for %1 minutes; your cards come after."), tostring(minutes))
    end
    UIManager:show(InfoMessage:new{
        text = greeting
            .. "\n" .. _("To stop: Tools > Zeitgeist > Morning."),
        timeout = 6,
    })
    return true
end

local function startCards(minutes)
    local st = loadState()
    local cards = cur:deckCards({})
    closeScreen()
    if #cards == 0 then
        showNext(cur:visionDeck() and _("No cards are due today.") or _("No cards are kept on this reader yet."))
        return
    end
    st.step, st.len = "cards", minutes * 60
    st.started, st.deadline = now(), now() + st.len
    saveState(st)
    schedule(st)
    session = { cards = cards, pos = 1, per = cur:visionPerScreen(), name = _("All") }
    session.on_end = guard(function()
        session = nil
        UIManager:unschedule(tick)
        showNext()
    end)
    cur:showVisionScreen(session)
end

local function showNotice(st)
    st.step = "notice"
    saveState(st)
    closeScreen()
    local p = cur:morningPacket() or {}
    local default = tonumber(p.vision_minutes) or DEFAULT_VISION_MINUTES
    local choices = {}
    for _i, n in ipairs(type(p.vision_choices) == "table" and p.vision_choices or DEFAULT_CHOICES) do
        local m = tonumber(n)
        if m then
            choices[#choices + 1] = {
                text = m == default and T(_("%1 min (usual)"), tostring(m)) or T(_("%1 min"), tostring(m)),
                callback = guard(function() startCards(m) end),
            }
        end
    end
    local due = #cur:deckCards({})
    local asks = due == 1 and _("1 card is due. How long?") or T(_("%1 cards are due. How long?"), tostring(due))
    screen = MorningScreen:new{
        title = _("Time for your vision cards"),
        detail = st.read and (readWords(st.read) .. "\n" .. asks) or asks,
        buttons = {
            choices,
            { { text = _("Skip the cards"), callback = guard(function() closeScreen() showNext() end) } },
            { { text = _("Stop for today"), callback = guard(function() finish() end) } },
        },
        on_back = guard(function() finish() end),
    }
    UIManager:show(screen)
end

-- alreadyRead goes to the cards with no reading asked for, or with what was left of it dropped.
local function alreadyRead(st, secs)
    st.step, st.read = "notice", math.floor(secs / 60)
    if not saveState(st) then return false end
    UIManager:unschedule(tick)
    openBook()
    showNotice(st)
    return true
end

finishCards = function()
    if session and not session.ended then
        cur:endVisionSession(session) -- calls session.on_end, which shows the next card
    else
        session = nil
        showNext()
    end
end

-- ── next, sync, sleep ────────────────────────────────────────────────────────

-- nextWords is the card's title and detail. The detail while asleep leaves the note out.
local function nextWords(day, note)
    local nxt = day.next
    local lines = {}
    local function words(title)
        local plain = table.concat(lines, "\n\n")
        if note then table.insert(lines, 1, note) end
        return title, table.concat(lines, "\n\n"), plain
    end
    if not day.date then
        lines[#lines + 1] = _("Your list for today is not on this reader. Sync to fetch it.")
        return words(_("Done for now"))
    end
    if not nxt then
        lines[#lines + 1] = _("Nothing more is on your list.")
        return words(_("Done for now"))
    end
    local when = {}
    if (nxt.time or "") ~= "" then when[#when + 1] = nxt.time end
    if tonumber(nxt.minutes) and nxt.minutes > 0 then when[#when + 1] = T(_("%1 min"), tostring(nxt.minutes)) end
    if #when > 0 then lines[#lines + 1] = table.concat(when, " · ") end
    return words(T(_("Next: %1"), nxt.name))
end

local function setStatus(text)
    if screen then
        screen.status = text
        screen:refresh()
    end
end

-- wakeCard gives a card drawn for sleep its buttons and words back.
local function wakeCard()
    if screen and screen.asleep then
        screen.asleep = nil
        screen:refresh()
    end
end

-- A sleep that has not happened leaves the card in use: unless the reader says it is asleep.
wakeCardIfAwake = function()
    if not Device.screen_saver_mode then wakeCard() end
end

local function cancelSleep()
    if not flow or flow.cancelled then return end
    flow.cancelled = true
    letSleepScreenBe()
    UIManager:unschedule(flow.sleep)
    if flow.synced ~= nil then setStatus(_("Staying awake.")) end
end

-- A touch anywhere keeps the reader awake. Only this has a grace: the buttons and Back always count.
local function touched()
    wakeCardIfAwake()
    if flow and now() - flow.shown >= TAP_GRACE then cancelSleep() end
end

local function goToSleep()
    if not flow or flow.cancelled then return end
    keepCardWhileAsleep()
    -- Back on top, above anything the network put up. Closing frees what the card was drawn with,
    -- so it is built anew: shown again as it was, KOReader crashes.
    if screen then
        UIManager:close(screen)
        screen.status = flow.said -- this stays on the screen all the while it sleeps: no countdown on it
        screen.asleep = { detail = flow.plain } -- and no buttons, which cannot work asleep
        screen:build()
        UIManager:show(screen)
        UIManager:scheduleIn(SLEEP_WRAP_LIFE, wakeCardIfAwake)
    end
    UIManager:suspend()
end

local function syncEnded(synced)
    local f = flow
    if not f then return end
    f.synced = synced
    local st = loadState()
    restoreWifi(st)
    st.step = "done"
    saveState(st)
    ZmSync.morning_busy = false
    if f.held then
        f.held = false
        UIManager:allowStandby()
    end
    local said = synced and _("Synced.") or _("Not synced. It all goes at the next sync.")
    f.said = said
    if f.cancelled then
        setStatus(said .. " " .. _("Staying awake."))
        return
    end
    setStatus(said .. " " .. T(_("Sleeping in %1 seconds. Touch to stay awake."), tostring(SLEEP_DELAY)))
    UIManager:scheduleIn(SLEEP_DELAY, f.sleep)
end

local function runSync()
    -- The reading goes FIRST and the grades after it, so that the server holds the morning in the
    -- order it happened. With no answer to the reading, the grades wait for the next sync, which
    -- sends them in the same order.
    local synced = cur:syncNow(false, false, "morning") == true
    if synced then cur:flushGrades() end
    syncEnded(synced)
end

local function poll()
    if not flow then return end
    if network():isConnected() then
        runSync()
    elseif now() >= flow.give_up then
        syncEnded(false)
    else
        UIManager:scheduleIn(WIFI_POLL, flow.poll)
    end
end

local function connectAndSync()
    if not flow then return end
    ZmSync.morning_busy = true
    UIManager:preventStandby()
    flow.held = true
    local net = network()
    if net:isConnected() then
        runSync()
        return
    end
    local st = loadState()
    -- A record already there is from before wifi was last put back: it holds the reader's own state.
    st.wifi = st.wifi or { was_on = net:isWifiOn() == true, was_flag = G_reader_settings:isTrue("wifi_was_on") }
    if not saveState(st) then -- what cannot be written down is not changed
        syncEnded(false)
        return
    end
    flow.give_up = now() + WIFI_WAIT
    pcall(function() net:enableWifi(nil, false) end)
    UIManager:scheduleIn(WIFI_POLL, flow.poll)
end

showNext = function(note)
    if flow and flow.synced == nil then return end -- one sync and sleep at a time
    UIManager:unschedule(tick)
    closeScreen()
    local st = loadState()
    st.step = "next"
    saveState(st)
    local title, detail, plain = nextWords(dayOf(cur:morningPacket()), note)
    -- When the card stops being worth showing to somebody waking the reader.
    local endsAt = epochToday((cur:morningPacket() or {}).window_end) or now()
    flow = { shown = now(), cancelled = false, expires = math.max(endsAt, now()) + ABANDON_AFTER, plain = plain }
    flow.sync = guard(connectAndSync)
    flow.poll = guard(poll)
    flow.sleep = guard(goToSleep)
    screen = MorningScreen:new{
        title = title, detail = detail, status = _("Syncing, then sleeping. Touch to stay awake."),
        buttons = {
            { { text = _("Back to the book"), callback = guard(function() cancelSleep() closeScreen() end) },
              { text = _("Stay awake"), callback = guard(cancelSleep) } },
        },
        on_touch = guard(touched),
        on_back = guard(function() cancelSleep() closeScreen() end),
    }
    UIManager.event_hook:registerWidget("InputEvent", screen)
    UIManager:show(screen)
    UIManager:scheduleIn(1, flow.sync) -- after the card has been painted
end

tick = guard(function()
    local st = loadState()
    if st.step ~= "read" and st.step ~= "cards" then return end
    if st.started and now() < st.started - 120 then -- the clock was set back: give the step its length again
        st.started, st.deadline = now(), now() + st.len
        saveState(st)
    end
    if now() < st.deadline then
        schedule(st)
    elseif st.step == "read" then
        showNotice(st)
    else
        finishCards()
    end
end)

resume = function(st)
    local p = cur:morningPacket() or {}
    local endsAt = epochToday(p.window_end)
    if endsAt and now() > endsAt + ABANDON_AFTER and not st.forced then
        finish()
        return
    end
    if st.step == "read" then
        -- st.goal is absent in a state written by the version before, where len was the whole goal.
        local goal = tonumber(st.goal or st.len)
        local secs = readSeconds()
        if goal and st.deadline and now() < st.deadline and goalMet(goal, secs) then
            alreadyRead(st, secs)
        else
            tick()
        end
    elseif st.step == "notice" then
        if not screen then showNotice(st) end
    elseif st.step == "cards" then
        if now() >= st.deadline then
            finishCards()
        elseif session and not session.ended then
            schedule(st)
        else
            -- KOReader was restarted during the cards: the rest of the timebox.
            startCards(math.max(1, math.ceil((st.deadline - now()) / 60)))
        end
    elseif st.step == "next" and not flow then
        showNext()
    end
end

-- morningStart is what opening the reader does: it resumes today's procedure, or starts one when it
-- is switched on and the hour is in the morning. With forced (the menu) it starts again, now.
function ZmSync:morningStart(forced)
    cur = self
    guard(function()
        if not clockSane() or (unsaved == today() and not forced) then return end
        local st = loadState()
        if st.date == today() and st.step and not forced then
            if ACTIVE[st.step] then resume(st) end
            return
        end
        if not forced then
            if not self:morningEnabled() then return end
            local p = self:morningPacket()
            local t = hm()
            if t < (p.window_start or "05:00") or t >= (p.window_end or "11:00") then return end
        end
        finish() -- anything left over from another morning, or from the run being started again
        st = loadState()
        st.date, st.forced = today(), forced or nil
        local day = dayOf(self:morningPacket())
        local minutes = tonumber(day.read_minutes) or DEFAULT_READ_MINUTES
        local secs = readSeconds()
        local started
        if goalMet(minutes * 60, secs) then
            started = alreadyRead(st, secs)
        else
            started = startRead(st, minutes, secs)
        end
        if not started and forced then
            UIManager:show(InfoMessage:new{ text = _("Not started: this reader could not save.") })
        end
    end)()
end

function ZmSync:morningStop()
    cur = self
    guard(function() finish() end)()
end

-- ── KOReader's events ────────────────────────────────────────────────────────

-- morningInit runs when the plugin is made. Anything left changed by a power cut is put back.
function ZmSync:morningInit()
    cur = self
    guard(function()
        local st = loadState()
        if st.wifi and not (flow and flow.synced == nil) then restoreWifi(st) end
        UIManager:nextTick(function() self:morningStart() end)
    end)()
end

function ZmSync:onReaderReady()
    self:morningStart()
    -- A book that opens is put on top of what is shown: the cards notice goes back above it.
    UIManager:nextTick(guard(function()
        if screen and loadState().step == "notice" then
            UIManager:close(screen)
            screen:build()
            UIManager:show(screen)
        end
    end))
end

function ZmSync:onResume()
    cur = self
    guard(function()
        letSleepScreenBe()
        wakeCard()
        -- The card left up from a sleep long ago gives way to the book.
        if screen and flow and flow.synced ~= nil and now() > flow.expires then closeScreen() end
        self:morningStart()
    end)()
end

function ZmSync:onSuspend()
    guard(function()
        if flow and flow.synced == nil then
            dropFlow() -- the state still says "next", so waking shows the card and syncs
        else
            unschedule()
            if flow then flow.cancelled = true end
        end
        letSleepScreenBe()
        restoreWifi(loadState())
    end)()
end

-- ── the menu ─────────────────────────────────────────────────────────────────

local STEP_NAMES = { read = _("reading"), notice = _("cards next"), cards = _("cards"), next = _("syncing"), done = _("done for today") }

function ZmSync:morningStatus()
    local p = self:morningPacket()
    if not p then return _("Sync once to fetch the morning settings") end
    if not p.enabled then return _("Off: switch it on in the settings on reader.zm.is") end
    local st = loadState()
    local text = T(_("%1 to %2"), p.window_start or "?", p.window_end or "?")
    if st.date == today() and st.step then text = text .. " · " .. (STEP_NAMES[st.step] or st.step) end
    return text
end

function ZmSync:morningMenu()
    return {
        text = _("Morning"),
        sub_item_table = {
            { text_func = function() return self:morningStatus() end, keep_menu_open = true, enabled_func = function() return false end },
            {
                text = _("Run the morning procedure on this reader"),
                checked_func = function() return not self.settings:isTrue("morning_off") end,
                callback = function()
                    if self.settings:isTrue("morning_off") then
                        self.settings:delSetting("morning_off")
                    else
                        self.settings:saveSetting("morning_off", true)
                        self:morningStop()
                    end
                    self.settings:flush()
                end,
            },
            { text = _("Stop this morning"), callback = function() self:morningStop() end },
            { text = _("Start now"), enabled_func = function() return self:isPaired() end, callback = function() self:morningStart(true) end },
        },
    }
end

end
