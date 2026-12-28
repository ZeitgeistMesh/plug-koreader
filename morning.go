package main

// morning.go — the morning procedure's settings and the "morning packet" an e-reader keeps.
//
// The procedure runs on the reader with no network: read for a while, then review Vision
// cards in a timebox, then be told the next thing on the day's list. What it needs to know
// is decided HERE, the evening before, and handed to the device in one small packet:
//
//	GET /api/morning          (the device's bearer token, like /api/ingest)
//	reader.morning.packet     (the same answer, as the person)
//
// Steps are found by what a habit IS, never by its name: the reading habit is the one whose
// match rule says activity type is reading, a Vision habit is one Vision manages
// (managed_by vision.review:*). "Next" is the first thing still to do that comes after the
// reading habit in the day's order, leaving the reading and Vision habits out. Both choices
// can be replaced in the settings.
//
// The packet carries no cards: the Vision deck the addon already keeps (/api/vision/due) is
// the pre-synced deck. It carries no done marks either: the pages the device uploads tick
// the reading habit and the grades it uploads tick the Vision habits, by the existing paths.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"xf/controller/pkg/dblib"
	"xf/controller/pkg/plugcfg"
	"xf/controller/pkg/plugrun"
	"xf/controller/pkg/xats"
)

const (
	collMorning = "reader_morning"
	morningID   = "settings"

	capMorningPacket      = "reader.morning.packet"
	capMorningSettingsGet = "reader.morning.settings.get"
	capMorningSettingsSet = "reader.morning.settings.set"

	capHabitsList   = "habits.habit.list"
	capHabitsDue    = "habits.due.list"
	capWakingGet    = "time.waking-hours.get"
	morningPeerWait = 8 * time.Second

	// The defaults. Every one is a setting.
	defaultReadMinutes   = 20
	defaultVisionMinutes = 10
	defaultWindowStart   = "05:00"
	defaultWindowEnd     = "11:00"
	windowDefaultHours   = 5 // after waking
	latestDefaultEnd     = "12:00"

	// packetDays is today and the days after it, so a reader that could not sync one evening
	// still has a list the next morning.
	packetDays = 4
)

var defaultVisionChoices = []int{5, 10, 15}

// MorningSettings is one person's choices. A zero value of each field means "the default".
type MorningSettings struct {
	ID            string `json:"id,omitempty"`
	Enabled       bool   `json:"enabled"`
	WindowStart   string `json:"window_start,omitempty"`
	WindowEnd     string `json:"window_end,omitempty"`
	ReadMinutes   int    `json:"read_minutes,omitempty"` // 0: the reading habit's time box, else 20
	VisionMinutes int    `json:"vision_minutes,omitempty"`
	VisionChoices []int  `json:"vision_choices,omitempty"`
	ReadHabit     string `json:"read_habit,omitempty"` // "": the one whose rule is reading
	NextHabit     string `json:"next_habit,omitempty"` // "": the next one after reading
}

// morningStep is one thing on the day's list as the reader shows it.
type morningStep struct {
	HabitID string `json:"habit_id"`
	Name    string `json:"name"`
	Time    string `json:"time,omitempty"`
	Minutes int    `json:"minutes,omitempty"` // its time box
}

type morningDay struct {
	Date        string       `json:"date"`
	ReadMinutes int          `json:"read_minutes"`
	Read        *morningStep `json:"read,omitempty"`
	Next        *morningStep `json:"next,omitempty"`
}

type morningPacket struct {
	OK            bool         `json:"ok"`
	Message       string       `json:"message,omitempty"`
	Enabled       bool         `json:"enabled"`
	GeneratedAt   int64        `json:"generated_at,omitempty"`
	WindowStart   string       `json:"window_start,omitempty"`
	WindowEnd     string       `json:"window_end,omitempty"`
	VisionMinutes int          `json:"vision_minutes,omitempty"`
	VisionChoices []int        `json:"vision_choices,omitempty"`
	Days          []morningDay `json:"days,omitempty"`
}

// habitRow is what of habits.habit.list the matching needs.
type habitRow struct {
	ID, Name, ManagedBy, Kind, Time string
	BoxMinutes                      int
	Archived, Reading, Morning      bool
}

func (h habitRow) vision() bool { return strings.HasPrefix(h.ManagedBy, "vision.review:") }

func (a *app) habitsJID() string { return plugcfg.Env("PLUG_READER_HABITS_JID", plugcfg.Svc("habits")) }
func (a *app) timeJID() string   { return plugcfg.Env("PLUG_READER_TIME_JID", plugcfg.Svc("time")) }

// peerCall is one bounded call to another app as the person. a.vision is the runtime's peer
// caller (any app, not only Vision); tests stand in for it.
func (a *app) peerCall(ctx context.Context, jid, capability, caller string, args map[string]any) (map[string]any, error) {
	if a.vision == nil {
		return nil, fmt.Errorf("not connected")
	}
	ctx, cancel := context.WithTimeout(ctx, morningPeerWait)
	defer cancel()
	out, err := a.vision.Call(ctx, jid, capability, caller, args)
	if err != nil {
		return nil, err
	}
	if e, _ := out["error"].(string); strings.TrimSpace(e) != "" {
		return nil, fmt.Errorf("%s", e)
	}
	return out, nil
}

func (a *app) loadMorning(ctx context.Context, tk dblib.TenantKey) (MorningSettings, error) {
	var s MorningSettings
	if a.morning == nil {
		return s, fmt.Errorf("the morning settings are not available")
	}
	all, err := a.morning.List(ctx, tk) // List, so that "none yet" is not an error and a failed read is one
	if err != nil {
		return s, err
	}
	for _, v := range all {
		if v.ID == morningID {
			return v, nil
		}
	}
	return s, nil
}

var clockRe = regexp.MustCompile(`^([01]?\d|2[0-3]):[0-5]\d$`)

// clockText is s as HH:MM, "" for empty.
func clockText(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !clockRe.MatchString(s) {
		return "", fmt.Errorf("a time is HH:MM, such as 07:00")
	}
	if len(s) == 4 {
		s = "0" + s
	}
	return s, nil
}

func minutesIn(v string, what string, max int) (int, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == "0" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > max {
		return 0, fmt.Errorf("%s is a number of minutes from 1 to %d", what, max)
	}
	return n, nil
}

func parseChoices(v string) ([]int, error) {
	var out []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := minutesIn(f, "a card review length", 60)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("card review lengths are numbers of minutes from 1 to 60, such as 5, 10, 15")
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) > 4 {
		return nil, fmt.Errorf("give at most four card review lengths")
	}
	slices.Sort(out)
	return out, nil
}

// applyMorning changes the fields that are present in meta and leaves the rest.
func applyMorning(s *MorningSettings, meta map[string]any) error {
	has := func(k string) (string, bool) {
		v, ok := plugrun.Lookup(meta, k)
		if !ok {
			return "", false
		}
		return strings.TrimSpace(fmt.Sprint(v)), true
	}
	if v, ok := has("enabled"); ok {
		s.Enabled = v == "true" || v == "on" || v == "1"
	}
	for _, f := range []struct {
		key string
		to  *string
	}{{"window_start", &s.WindowStart}, {"window_end", &s.WindowEnd}} {
		if v, ok := has(f.key); ok {
			c, err := clockText(v)
			if err != nil {
				return err
			}
			*f.to = c
		}
	}
	if s.WindowStart != "" && s.WindowEnd != "" && s.WindowStart >= s.WindowEnd {
		return fmt.Errorf("the morning has to end after it starts")
	}
	if v, ok := has("read_minutes"); ok {
		n, err := minutesIn(v, "the reading length", 180)
		if err != nil {
			return err
		}
		s.ReadMinutes = n
	}
	if v, ok := has("vision_minutes"); ok {
		n, err := minutesIn(v, "the card review length", 60)
		if err != nil {
			return err
		}
		s.VisionMinutes = n
	}
	if v, ok := has("vision_choices"); ok {
		c, err := parseChoices(v)
		if err != nil {
			return err
		}
		s.VisionChoices = c
	}
	if v, ok := has("read_habit"); ok {
		s.ReadHabit = v
	}
	if v, ok := has("next_habit"); ok {
		s.NextHabit = v
	}
	return nil
}

// visionLengths is the default review length and the choices offered; the default is always
// one of them.
func (s MorningSettings) visionLengths() (int, []int) {
	n := s.VisionMinutes
	if n == 0 {
		n = defaultVisionMinutes
	}
	choices := slices.Clone(s.VisionChoices)
	if len(choices) == 0 {
		choices = slices.Clone(defaultVisionChoices)
	}
	if !slices.Contains(choices, n) {
		choices = append(choices, n)
		slices.Sort(choices)
	}
	return n, choices
}

// window is the hours in which opening the reader starts the procedure. An end the person did
// not set follows the start, which follows Time's waking hours.
func (a *app) window(ctx context.Context, caller string, s MorningSettings) (string, string) {
	start, end := s.WindowStart, s.WindowEnd
	if start == "" {
		if out, err := a.peerCall(ctx, a.timeJID(), capWakingGet, caller, map[string]any{}); err == nil {
			start, _ = clockText(plugrun.Str(out, "start"))
		}
		if start == "" || (end != "" && start >= end) {
			start = defaultWindowStart
		}
		// An end set before the usual start: the window is the hours before it, not none at all.
		if end != "" && start >= end {
			start = "00:00"
			if t, err := time.Parse("15:04", end); err == nil && t.Hour() >= windowDefaultHours {
				start = t.Add(-windowDefaultHours * time.Hour).Format("15:04")
			}
		}
	}
	if end == "" {
		t, err := time.Parse("15:04", start)
		if err != nil {
			return defaultWindowStart, defaultWindowEnd
		}
		end = t.Add(windowDefaultHours * time.Hour).Format("15:04")
		if end > latestDefaultEnd {
			end = latestDefaultEnd
		}
		if end <= start { // somebody who wakes after noon
			end = "23:59"
		}
	}
	return start, end
}

func habitRows(meta map[string]any) []habitRow {
	raw, _ := meta["habits"].([]any)
	out := make([]habitRow, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		h := habitRow{ID: plugrun.Str(m, "id"), Name: strings.TrimSpace(plugrun.Str(m, "name")),
			ManagedBy: plugrun.Str(m, "managed_by"), Kind: plugrun.Str(m, "kind"), Time: plugrun.Str(m, "time")}
		h.Archived, _ = m["archived"].(bool)
		if v, ok := m["box_minutes"].(float64); ok {
			h.BoxMinutes = int(v)
		} else if v, ok := m["box_minutes"].(int); ok {
			h.BoxMinutes = v
		}
		rule, _ := m["match_rule"].(map[string]any)
		conds, _ := rule["conditions"].([]any)
		for _, c := range conds {
			cm, _ := c.(map[string]any)
			switch plugrun.Str(cm, "field") {
			case "activity_type":
				if v := strings.ToLower(strings.TrimSpace(plugrun.Str(cm, "verb"))); v == "reading" || v == "read" {
					h.Reading = true
				}
			case "time_of_day":
				h.Morning = h.Morning || plugrun.Str(cm, "preset") == "morning"
			}
		}
		if h.ID != "" {
			out = append(out, h)
		}
	}
	return out
}

// dayItem is a row of habits.due.list.
type dayItem struct{ id, name, at, state string }

func dayItems(meta map[string]any) []dayItem {
	raw, _ := meta["due"].([]any)
	out := make([]dayItem, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, dayItem{id: plugrun.Str(m, "habit_id"), name: strings.TrimSpace(plugrun.Str(m, "name")),
			at: plugrun.Str(m, "time"), state: plugrun.Str(m, "state")})
	}
	// The day's order: by the clock, the untimed last, then by name.
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.at != y.at {
			return x.at != "" && (y.at == "" || x.at < y.at)
		}
		return strings.ToLower(x.name) < strings.ToLower(y.name)
	})
	return out
}

// readingHabit is the day's reading habit: the chosen one, else one whose rule says reading,
// a morning one before any other, then the earliest.
func readingHabit(chosen string, byID map[string]habitRow, day []dayItem) int {
	best := -1
	for i, it := range day {
		h, ok := byID[it.id]
		if !ok {
			continue
		}
		if chosen != "" {
			if h.ID == chosen {
				return i
			}
			continue
		}
		if !h.Reading || h.Kind == "reduce" {
			continue
		}
		if best < 0 || (h.Morning && !byID[day[best].id].Morning) {
			best = i
		}
	}
	return best
}

// matchDay picks the reading step and the next step out of one day's list.
func matchDay(s MorningSettings, byID map[string]habitRow, date string, day []dayItem) morningDay {
	out := morningDay{Date: date, ReadMinutes: s.ReadMinutes}
	step := func(it dayItem) *morningStep {
		return &morningStep{HabitID: it.id, Name: it.name, Time: it.at, Minutes: byID[it.id].BoxMinutes}
	}
	read := readingHabit(s.ReadHabit, byID, day)
	if read >= 0 {
		out.Read = step(day[read])
		if out.ReadMinutes == 0 {
			out.ReadMinutes = out.Read.Minutes
		}
	}
	if out.ReadMinutes == 0 {
		out.ReadMinutes = defaultReadMinutes
	}
	usable := func(i int) bool {
		it := day[i]
		h, ok := byID[it.id]
		settled := it.state == "done" || it.state == "paused" || it.state == "no" || it.state == "at_least"
		return ok && i != read && !settled && h.Kind != "reduce"
	}
	if s.NextHabit != "" {
		for i, it := range day {
			if it.id == s.NextHabit && usable(i) {
				out.Next = step(it)
				return out
			}
		}
		// Not on this day's list (or already done): fall through to the matched one.
	}
	// After the reading habit; with none, after the last Vision habit.
	from := read
	if read < 0 {
		for i, it := range day {
			if byID[it.id].vision() {
				from = i
			}
		}
	}
	for i := from + 1; i < len(day); i++ {
		if usable(i) && !byID[day[i].id].vision() {
			out.Next = step(day[i])
			break
		}
	}
	return out
}

// morningPacketFor builds the packet. An error means "keep the packet you have": a list that
// could not be read must never replace one that could.
func (a *app) morningPacketFor(ctx context.Context, caller string, tk dblib.TenantKey, now time.Time) (morningPacket, error) {
	s, err := a.loadMorning(ctx, tk)
	if err != nil {
		return morningPacket{}, fmt.Errorf("the morning settings could not be read")
	}
	if !s.Enabled {
		return morningPacket{OK: true, Enabled: false}, nil
	}
	list, err := a.peerCall(ctx, a.habitsJID(), capHabitsList, caller, map[string]any{})
	if err != nil {
		return morningPacket{}, fmt.Errorf("Habits did not answer")
	}
	byID := map[string]habitRow{}
	for _, h := range habitRows(list) {
		if !h.Archived {
			byID[h.ID] = h
		}
	}
	p := morningPacket{OK: true, Enabled: true, GeneratedAt: now.Unix()}
	p.WindowStart, p.WindowEnd = a.window(ctx, caller, s)
	p.VisionMinutes, p.VisionChoices = s.visionLengths()
	local := now.In(a.deviceLoc(ctx, tk))
	for d := range packetDays {
		date := local.AddDate(0, 0, d).Format("2006-01-02")
		due, err := a.peerCall(ctx, a.habitsJID(), capHabitsDue, caller, map[string]any{"date": date, "include_done": true})
		if err != nil {
			return morningPacket{}, fmt.Errorf("Habits did not answer")
		}
		day := matchDay(s, byID, date, dayItems(due))
		p.Days = append(p.Days, day)
	}
	return p, nil
}

// serveMorningPacket is GET /api/morning, for a paired device.
func (a *app) serveMorningPacket(w http.ResponseWriter, r *http.Request) {
	caller, ok := a.visionCaller(w, r, http.MethodGet)
	if !ok {
		return
	}
	p, err := a.morningPacketFor(r.Context(), caller, tenant(caller), time.Now())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ── capabilities ─────────────────────────────────────────────────────────────

func morningCapabilities() []xats.Capability {
	sec := []map[string]any{{"type": "oauth2", "scopes": []any{scopeUser}}}
	mk := func(name, title, desc string, ro bool, props map[string]any) xats.Capability {
		c := xats.Capability{
			Name: name, Command: name, Title: title, Description: desc, Icon: "fa-solid fa-sun",
			RequiredScopes: []string{scopeUser}, Security: sec, ExposeToMCP: true,
			InputSchema: map[string]any{"type": "object", "properties": props},
		}
		if ro {
			c.Annotations = map[string]any{"readOnlyHint": true}
		}
		return c
	}
	field := func(typ, title, d string) map[string]any {
		return map[string]any{"type": typ, "title": title, "description": d}
	}
	return []xats.Capability{
		mk(capMorningPacket, "Morning Procedure Packet",
			"What your e-reader keeps for tomorrow morning: the hours, the reading length, the card review lengths and, for each of the next days, the reading habit and what comes next.",
			true, map[string]any{}),
		mk(capMorningSettingsGet, "Morning Procedure Settings", "Your choices for the e-reader's morning procedure.", true, map[string]any{}),
		mk(capMorningSettingsSet, "Save Morning Procedure Settings",
			"Change the e-reader's morning procedure. Only the fields you give change; an empty value returns to the default.",
			false, map[string]any{
				"enabled":        field("boolean", "Switched on", "run the procedure when the e-reader is opened in the morning"),
				"window_start":   field("string", "Morning starts", "HH:MM; empty follows your waking hours in Time"),
				"window_end":     field("string", "Morning ends", "HH:MM"),
				"read_minutes":   field("integer", "Reading minutes", "empty uses the reading habit's time box, else 20"),
				"vision_minutes": field("integer", "Card review minutes", "the length offered first; empty is 10"),
				"vision_choices": field("string", "Card review lengths", "up to four, such as 5, 10, 15"),
				"read_habit":     field("string", "Reading habit", "a habit's id; empty takes the one whose rule is reading"),
				"next_habit":     field("string", "Next habit", "a habit's id; empty takes the one after reading"),
			}),
	}
}

func settingsMap(s MorningSettings) map[string]any {
	n, choices := s.visionLengths()
	return map[string]any{
		"enabled": s.Enabled, "window_start": s.WindowStart, "window_end": s.WindowEnd, "read_minutes": s.ReadMinutes,
		"vision_minutes": n, "vision_choices": choices, "read_habit": s.ReadHabit, "next_habit": s.NextHabit,
	}
}

func (a *app) handleMorningSettingsSet(ctx context.Context, caller string, tk dblib.TenantKey, meta map[string]any) map[string]any {
	if caller == "" {
		return errMap("not signed in")
	}
	s, err := a.loadMorning(ctx, tk)
	if err != nil {
		return errMap("could not read your morning settings")
	}
	if err := applyMorning(&s, meta); err != nil {
		return errMap(err.Error())
	}
	s.ID = morningID
	if err := a.morning.Put(ctx, tk, morningID, &s); err != nil {
		return errMap("could not save your morning settings")
	}
	out := settingsMap(s)
	out["ok"], out["body"] = true, "Saved. Your e-reader picks it up at its next sync."
	return out
}

func (a *app) dispatchMorning(ctx context.Context, node, caller string, tk dblib.TenantKey, meta map[string]any) map[string]any {
	if caller == "" {
		return errMap("not signed in")
	}
	switch node {
	case capMorningSettingsSet:
		return a.handleMorningSettingsSet(ctx, caller, tk, meta)
	case capMorningSettingsGet:
		s, err := a.loadMorning(ctx, tk)
		if err != nil {
			return errMap("could not read your morning settings")
		}
		out := settingsMap(s)
		out["body"] = "Morning procedure: off."
		if s.Enabled {
			out["body"] = "Morning procedure: on."
		}
		return out
	}
	p, err := a.morningPacketFor(ctx, caller, tk, time.Now())
	if err != nil {
		return errMap(err.Error())
	}
	var out map[string]any
	b, err := json.Marshal(p)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return errMap("could not build the packet")
	}
	out["body"] = "Morning procedure: off."
	if p.Enabled {
		out["body"] = fmt.Sprintf("Morning procedure: on, %s to %s.", p.WindowStart, p.WindowEnd)
	}
	return out
}
