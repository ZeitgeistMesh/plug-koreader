package main

import (
	"encoding/json"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// morningPeers answers Habits and Time. Every name and id here is made up.
type morningPeers struct {
	mu     sync.Mutex
	habits []any
	due    map[string][]any // by date; "" answers any date
	waking string
	fail   string // the capability that fails
	calls  []string
}

func (p *morningPeers) Call(_ context.Context, _, capability, caller string, args map[string]any) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, caller+" "+capability)
	if capability == p.fail {
		return nil, fmt.Errorf("down")
	}
	switch capability {
	case capHabitsList:
		return map[string]any{"habits": p.habits}, nil
	case capHabitsDue:
		d, _ := args["date"].(string)
		rows, ok := p.due[d]
		if !ok {
			rows = p.due[""]
		}
		return map[string]any{"due": rows}, nil
	case capWakingGet:
		return map[string]any{"start": p.waking, "end": "22:00"}, nil
	}
	return nil, fmt.Errorf("unexpected %s", capability)
}

func rule(verb, preset string) map[string]any {
	conds := []any{map[string]any{"field": "activity_type", "op": "is", "verb": verb}}
	if preset != "" {
		conds = append(conds, map[string]any{"field": "time_of_day", "op": "within", "preset": preset})
	}
	return map[string]any{"conditions": conds}
}

func habit(id, name string, extra map[string]any) map[string]any {
	m := map[string]any{"id": id, "name": name, "type": "bool", "box_minutes": float64(0), "archived": false}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func due(id, name, at, state string) map[string]any {
	return map[string]any{"habit_id": id, "name": name, "time": at, "state": state}
}

func morningFixture() *morningPeers {
	return &morningPeers{
		waking: "06:30",
		habits: []any{
			habit("stretch", "Stretch", nil),
			habit("late", "Night pages", map[string]any{"match_rule": rule("reading", "")}),
			habit("read", "Pages with breakfast", map[string]any{"box_minutes": float64(25), "match_rule": rule("reading", "morning")}),
			habit("walk", "Round the park", map[string]any{"box_minutes": float64(30), "match_rule": rule("walk", "morning")}),
			habit("cards", "Card review", map[string]any{"managed_by": "vision.review:koreader"}),
			habit("desk", "Tidy the desk", nil),
			habit("bad", "Snack", map[string]any{"kind": "reduce"}),
		},
		due: map[string][]any{"": {
			due("desk", "Tidy the desk", "09:30", "todo"),
			due("cards", "Card review", "08:45", "todo"),
			due("late", "Night pages", "22:00", "todo"),
			due("walk", "Round the park", "08:25", "todo"),
			due("read", "Pages with breakfast", "08:00", "todo"),
			due("stretch", "Stretch", "07:20", "todo"),
			due("bad", "Snack", "08:10", "todo"),
		}},
	}
}

func morningApp(t *testing.T, p *morningPeers, meta map[string]any) *app {
	t.Helper()
	a := testApp()
	a.vision = p
	if meta != nil {
		if out := a.dispatch(t.Context(), capMorningSettingsSet, meta); out["error"] != nil {
			t.Fatalf("save: %v", out["error"])
		}
	}
	return a
}

const who = "reader@example.test"

func on(extra map[string]any) map[string]any {
	m := map[string]any{"caller_user_id": who, "enabled": true}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func packetOf(t *testing.T, a *app) morningPacket {
	t.Helper()
	p, err := a.morningPacketFor(t.Context(), who, tenant(who), time.Date(2027, 3, 1, 21, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMorningIsOffUntilSwitchedOn(t *testing.T) {
	peers := morningFixture()
	p := packetOf(t, morningApp(t, peers, nil))
	if !p.OK || p.Enabled || len(p.Days) != 0 {
		t.Fatalf("got %+v", p)
	}
	if len(peers.calls) != 0 {
		t.Fatalf("asked other apps with the feature off: %v", peers.calls)
	}
}

func TestMorningPacketMatchesByWhatAHabitIs(t *testing.T) {
	p := packetOf(t, morningApp(t, morningFixture(), on(nil)))
	if len(p.Days) != packetDays || p.Days[0].Date != "2027-03-01" || p.Days[3].Date != "2027-03-04" {
		t.Fatalf("days: %+v", p.Days)
	}
	d := p.Days[0]
	if d.Read == nil || d.Read.HabitID != "read" || d.ReadMinutes != 25 {
		t.Fatalf("read: %+v %d", d.Read, d.ReadMinutes)
	}
	// The bad habit at 08:10 is skipped; the walk comes after reading and before the cards' own time.
	if d.Next == nil || d.Next.HabitID != "walk" || d.Next.Minutes != 30 || d.Next.Time != "08:25" {
		t.Fatalf("next: %+v", d.Next)
	}
	if p.WindowStart != "06:30" || p.WindowEnd != "11:30" || p.VisionMinutes != 10 || fmt.Sprint(p.VisionChoices) != "[5 10 15]" {
		t.Fatalf("defaults: %+v", p)
	}
}

func TestMorningSettingsWin(t *testing.T) {
	a := morningApp(t, morningFixture(), on(map[string]any{
		"read_minutes": 40, "next_habit": "desk", "window_start": "5:00", "window_end": "09:00",
		"vision_minutes": 7, "vision_choices": "15, 5"}))
	p := packetOf(t, a)
	d := p.Days[0]
	if d.ReadMinutes != 40 || d.Next.HabitID != "desk" || p.WindowStart != "05:00" || p.WindowEnd != "09:00" {
		t.Fatalf("got %+v %+v", p, d)
	}
	if p.VisionMinutes != 7 || fmt.Sprint(p.VisionChoices) != "[5 7 15]" {
		t.Fatalf("lengths: %d %v", p.VisionMinutes, p.VisionChoices)
	}
	// Only what is given changes.
	a.dispatch(t.Context(), capMorningSettingsSet, map[string]any{"caller_user_id": who, "read_minutes": ""})
	p = packetOf(t, a)
	if p.Days[0].ReadMinutes != 25 || p.Days[0].Next.HabitID != "desk" || !p.Enabled {
		t.Fatalf("after clearing the reading length: %+v", p.Days[0])
	}
}

func TestMorningSkipsWhatIsAlreadyDone(t *testing.T) {
	peers := morningFixture()
	peers.due["2027-03-01"] = []any{
		due("read", "Pages with breakfast", "08:00", "todo"),
		due("walk", "Round the park", "08:25", "done"),
		due("cards", "Card review", "08:45", "todo"),
		due("desk", "Tidy the desk", "09:30", "todo"),
	}
	p := packetOf(t, morningApp(t, peers, on(nil)))
	if p.Days[0].Next.HabitID != "desk" || p.Days[1].Next.HabitID != "walk" {
		t.Fatalf("today %+v, tomorrow %+v", p.Days[0].Next, p.Days[1].Next)
	}
}

// A habit answered No is settled for the day, with or without its smaller step.
func TestMorningSkipsAHabitAnsweredNo(t *testing.T) {
	for _, state := range []string{"no", "at_least"} {
		peers := morningFixture()
		peers.due["2027-03-01"] = []any{
			due("read", "Pages with breakfast", "08:00", "todo"),
			due("walk", "Round the park", "08:25", state),
			due("desk", "Tidy the desk", "09:30", "todo"),
		}
		p := packetOf(t, morningApp(t, peers, on(nil)))
		if got := p.Days[0].Next.HabitID; got != "desk" {
			t.Fatalf("%s: next is %q", state, got)
		}
	}
}

func TestMorningWithNoReadingHabit(t *testing.T) {
	peers := morningFixture()
	peers.due[""] = []any{due("stretch", "Stretch", "07:20", "todo"), due("cards", "Card review", "08:45", "todo"), due("desk", "Tidy the desk", "09:30", "todo")}
	d := packetOf(t, morningApp(t, peers, on(nil))).Days[0]
	if d.Read != nil || d.ReadMinutes != defaultReadMinutes || d.Next.HabitID != "desk" {
		t.Fatalf("got %+v", d)
	}
}

func TestMorningWindowEndingBeforeItsUsualStart(t *testing.T) {
	for _, c := range []struct{ end, start string }{{"04:00", "00:00"}, {"05:00", "00:00"}, {"06:00", "05:00"}} {
		p := packetOf(t, morningApp(t, morningFixture(), on(map[string]any{"window_end": c.end})))
		if p.WindowStart != c.start || p.WindowEnd != c.end || p.WindowStart >= p.WindowEnd {
			t.Fatalf("end %s gave %s-%s", c.end, p.WindowStart, p.WindowEnd)
		}
	}
}

// A list that cannot be read must not become an empty packet: the device would replace a good one with it.
func TestMorningPeerFailureKeepsTheOldPacket(t *testing.T) {
	for _, c := range []string{capHabitsList, capHabitsDue} {
		peers := morningFixture()
		a := morningApp(t, peers, on(nil))
		peers.fail = c
		if _, err := a.morningPacketFor(t.Context(), who, tenant(who), time.Now()); err == nil {
			t.Fatalf("%s failing gave a packet", c)
		}
		if out := a.dispatch(t.Context(), capMorningPacket, map[string]any{"caller_user_id": who}); out["error"] == nil {
			t.Fatalf("%s failing gave %v", c, out)
		}
	}
	// Waking hours are only a default: their failure is not the packet's.
	peers := morningFixture()
	a := morningApp(t, peers, on(nil))
	peers.fail = capWakingGet
	if p := packetOf(t, a); p.WindowStart != defaultWindowStart || p.WindowEnd != "10:00" {
		t.Fatalf("window %s-%s", p.WindowStart, p.WindowEnd)
	}
}

func TestMorningSettingsRefuseNonsense(t *testing.T) {
	a := morningApp(t, morningFixture(), nil)
	for _, m := range []map[string]any{
		{"window_start": "25:00"}, {"window_start": "09:00", "window_end": "08:00"}, {"read_minutes": "-1"},
		{"vision_minutes": "900"}, {"vision_choices": "5, x"}, {"vision_choices": "1,2,3,4,5"},
	} {
		m["caller_user_id"] = who
		if out := a.dispatch(t.Context(), capMorningSettingsSet, m); out["error"] == nil {
			t.Errorf("%v was saved", m)
		}
	}
	if out := a.dispatch(t.Context(), capMorningSettingsSet, map[string]any{"enabled": true}); out["error"] == nil {
		t.Error("saved for nobody")
	}
}

func TestMorningEndpointNeedsAPairedDevice(t *testing.T) {
	a := morningApp(t, morningFixture(), on(nil))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/morning", nil)
	r.Header.Set("Authorization", "Bearer nothing")
	a.serveMorningPacket(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestMorningSettingsSection(t *testing.T) {
	a := morningApp(t, morningFixture(), on(map[string]any{"read_habit": "read"}))
	body := a.morningSection(t.Context(), who, tenant(who), "Saved.", false)
	for _, want := range []string{
		`name="enabled" checked`, `value="read" selected`, "Pages with breakfast", "then your cards, then Round the park",
		"Card grades count towards Card review", `value="` + morningSave + `"`, "Saved.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, ">Snack<") {
		t.Error("a habit to cut down on is offered as a step")
	}
	// The form post: an unticked box switches it off.
	r := httptest.NewRequest(http.MethodPost, settingsPath, strings.NewReader("do="+morningSave+"&read_habit=read&window_start=07%3A00"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if note, bad := a.settingsAction(r, who); bad {
		t.Fatal(note)
	}
	s, err := a.loadMorning(t.Context(), tenant(who))
	if err != nil || s.Enabled || s.WindowStart != "07:00" || s.ReadHabit != "read" {
		t.Fatalf("%+v %v", s, err)
	}
}

// Pairing and syncing name the account the same way, or a reader would drop its grades for nothing.
func TestPairingAndSyncingNameTheSameAccount(t *testing.T) {
	a := testApp()
	pc, err := newPairCode(tenant(who))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.pairCodes.Put(t.Context(), pairCodeTenant(), pc.ID, &pc); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.serveAPIPair(w, httptest.NewRequest(http.MethodPost, "/api/pair", strings.NewReader(`{"code":"`+pc.ID+`"}`)))
	var paired pairReply
	if err := json.Unmarshal(w.Body.Bytes(), &paired); err != nil || paired.Token == "" {
		t.Fatalf("pairing: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(`{"events":[]}`))
	r.Header.Set("Authorization", "Bearer "+paired.Token)
	w = httptest.NewRecorder()
	a.serveIngest(w, r)
	var synced ingestReply
	if err := json.Unmarshal(w.Body.Bytes(), &synced); err != nil || synced.Account == "" || synced.Account != paired.Account {
		t.Fatalf("paired %q, sync %q: %s", paired.Account, synced.Account, w.Body)
	}
	if strings.Contains(paired.Account, who) || paired.Account == accountID("someone else") {
		t.Fatalf("account id %q", paired.Account)
	}
}
