package main

// morningweb.go — the morning procedure's section of the settings page. It shows which habits
// were matched, so a person sees what their reader will say before the morning comes.

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"xf/controller/pkg/dblib"
	"xf/controller/pkg/webui"
)

const morningSave = "morning-save"

// morningForm is what the settings form sends, as the fields applyMorning reads. An unticked
// box sends nothing, which means off.
func morningForm(r *http.Request) map[string]any {
	meta := map[string]any{"enabled": r.FormValue("enabled") == "on"}
	for _, k := range []string{"window_start", "window_end", "read_minutes", "vision_minutes", "vision_choices", "read_habit", "next_habit"} {
		meta[k] = r.FormValue(k)
	}
	return meta
}

func habitSelect(id, name, selected, auto string, habits []habitRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<select id="%s" name="%s"><option value="">%s</option>`, id, name, html.EscapeString(auto))
	found := selected == ""
	for _, h := range habits {
		sel := ""
		if h.ID == selected {
			sel, found = " selected", true
		}
		fmt.Fprintf(&b, `<option value="%s"%s>%s</option>`, html.EscapeString(h.ID), sel, html.EscapeString(h.Name))
	}
	if !found { // a choice whose habit could not be listed is kept, not silently dropped by a save
		fmt.Fprintf(&b, `<option value="%s" selected>Your chosen habit</option>`, html.EscapeString(selected))
	}
	b.WriteString(`</select>`)
	return b.String()
}

// morningSection draws the form. note and bad are the result of a save just made.
func (a *app) morningSection(ctx context.Context, caller string, tk dblib.TenantKey, note string, bad bool) string {
	s, err := a.loadMorning(ctx, tk)
	if err != nil {
		return `<div class="rd-morning"><h3>Morning on your e-reader</h3><p class="rd-result bad" role="status">Your morning settings could not be read. Reload to try again.</p></div>`
	}
	var habits []habitRow
	matched := ""
	if list, err := a.peerCall(ctx, a.habitsJID(), capHabitsList, caller, map[string]any{}); err == nil {
		byID := map[string]habitRow{}
		for _, h := range habitRows(list) {
			if !h.Archived {
				byID[h.ID] = h
				if h.Kind != "reduce" {
					habits = append(habits, h)
				}
			}
		}
		sort.Slice(habits, func(i, j int) bool { return strings.ToLower(habits[i].Name) < strings.ToLower(habits[j].Name) })
		matched = a.morningMatchLine(ctx, caller, tk, s, byID)
	} else {
		matched = "Habits did not answer, so the matched habits are not shown."
	}
	_, choices := s.visionLengths()
	var parts []string
	for _, c := range choices {
		parts = append(parts, strconv.Itoa(c))
	}
	num := func(n int) string {
		if n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	var b strings.Builder
	b.WriteString(`<div class="rd-morning"><h3>Morning on your e-reader</h3>`)
	b.WriteString(`<p class="hint">Open your reader in the morning: it lets you read, then asks you to review your cards for a set time, tells you what comes next, syncs and goes to sleep. Everything works with no network; the sync happens at the end.</p>`)
	fmt.Fprintf(&b, `<form class="rd-form" method="post" action="%s" hx-post="%s" hx-target="#%s" hx-select="#%s" hx-swap="outerHTML">`,
		settingsPath, settingsPath, settingsRoot, settingsRoot)
	checked := ""
	if s.Enabled {
		checked = " checked"
	}
	fmt.Fprintf(&b, `<div class="rd-field"><label><input type="checkbox" name="enabled"%s> Run the morning procedure</label></div>`, checked)
	field := func(id, label, control, help string) {
		fmt.Fprintf(&b, `<div class="rd-field"><label for="%s">%s</label>%s<p class="hint">%s</p></div>`, id, html.EscapeString(label), control, html.EscapeString(help))
	}
	input := func(id, name, typ, value, extra string) string {
		return fmt.Sprintf(`<input id="%s" type="%s" name="%s" value="%s"%s>`, id, typ, name, html.EscapeString(value), extra)
	}
	start, end := a.window(ctx, caller, s)
	field("mo-start", "Morning starts", input("mo-start", "window_start", "time", s.WindowStart, ""), "Empty follows your waking hours. Now: "+start+".")
	field("mo-end", "Morning ends", input("mo-end", "window_end", "time", s.WindowEnd, ""), "Opening the reader after this does nothing. Now: "+end+".")
	field("mo-read", "Reading minutes", input("mo-read", "read_minutes", "number", num(s.ReadMinutes), ` min="1" max="180"`),
		"Empty uses your reading habit's time box, else 20.")
	field("mo-vision", "Card review minutes", input("mo-vision", "vision_minutes", "number", num(s.VisionMinutes), ` min="1" max="60"`),
		"The length offered first. Empty is 10.")
	field("mo-choices", "Card review lengths", input("mo-choices", "vision_choices", "text", strings.Join(parts, ", "), ` maxlength="30"`),
		"Up to four, in minutes.")
	field("mo-rh", "Reading habit", habitSelect("mo-rh", "read_habit", s.ReadHabit, "Automatic: the reading habit", habits),
		"Automatic takes the habit whose rule is reading.")
	field("mo-nh", "Next habit", habitSelect("mo-nh", "next_habit", s.NextHabit, "Automatic: the next one after reading", habits),
		"What the reader names when the cards are done.")
	fmt.Fprintf(&b, `<p class="hint">%s</p>`, html.EscapeString(matched))
	b.WriteString(string(webui.ButtonRow(
		webui.IconTextButton("fa-solid fa-floppy-disk", ui.BtnSave, webui.BtnOpts{Kind: "primary", Type: "submit", Attrs: `name="do" value="` + morningSave + `"`}))))
	if note != "" {
		state := "ok"
		if bad {
			state = "bad"
		}
		fmt.Fprintf(&b, `<p class="rd-result %s" role="status"><span class="rd-msg">%s</span></p>`, state, html.EscapeString(note))
	}
	b.WriteString(`</form></div>`)
	return b.String()
}

// morningMatchLine says in one sentence what today's list gives.
func (a *app) morningMatchLine(ctx context.Context, caller string, tk dblib.TenantKey, s MorningSettings, byID map[string]habitRow) string {
	date := time.Now().In(a.deviceLoc(ctx, tk)).Format("2006-01-02")
	due, err := a.peerCall(ctx, a.habitsJID(), capHabitsDue, caller, map[string]any{"date": date, "include_done": true})
	if err != nil {
		return "Habits did not answer, so today's list is not shown."
	}
	day := matchDay(s, byID, date, dayItems(due))
	var cards []string
	for _, h := range byID {
		if h.vision() {
			cards = append(cards, h.Name)
		}
	}
	sort.Strings(cards)
	read, next := "none found", "nothing more today"
	if day.Read != nil {
		read = day.Read.Name
	}
	if day.Next != nil {
		next = day.Next.Name
	}
	line := fmt.Sprintf("Today: reading habit %s (%d minutes), then your cards, then %s.", read, day.ReadMinutes, next)
	if len(cards) > 0 {
		line += " Card grades count towards " + strings.Join(cards, ", ") + "."
	}
	return line
}
