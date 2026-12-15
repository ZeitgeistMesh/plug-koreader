package main

// The review deck on the reader: the three /api/vision endpoints a paired device calls.
// vision is a fake, so these pin what THIS plug does: authenticate on the token, call vision
// as the person who paired, shape the answer for a small screen, and never turn a failure
// into an empty deck.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// reviewVision answers the three review capabilities and records each call.
type reviewVision struct {
	mu    sync.Mutex
	calls []reviewCall
	fail  error
	tree  map[string]any
	due   map[string]any
	grade map[string]any
	// browse is vision.review.browse's answer; browseBy, when set, answers per call instead (so a test can page).
	browse   map[string]any
	browseBy func(args map[string]any) map[string]any
}

type reviewCall struct {
	capability, caller string
	args               map[string]any
}

func (f *reviewVision) Call(_ context.Context, _, capability, caller string, args map[string]any) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, reviewCall{capability, caller, args})
	if f.fail != nil {
		return nil, f.fail
	}
	switch capability {
	case capVisionReviewTree:
		return f.tree, nil
	case capVisionReviewDue:
		return f.due, nil
	case capVisionReviewGrade:
		return f.grade, nil
	case capVisionReviewBrowse:
		if f.browseBy != nil {
			return f.browseBy(args), nil
		}
		return f.browse, nil
	}
	return nil, fmt.Errorf("unexpected %s", capability)
}

func (f *reviewVision) last() reviewCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return reviewCall{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *reviewVision) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newReviewVision() *reviewVision {
	return &reviewVision{
		tree: map[string]any{"count": 5, "due": 3, "nodes": []any{
			map[string]any{"label": "Reader quotes", "path": []any{"Reader quotes"}, "at": "Reader quotes", "count": 4, "due": 2, "children": []any{
				map[string]any{"label": "A Book", "path": []any{"Reader quotes", "A Book"}, "at": "Reader quotes/A Book", "count": 4, "due": 2, "children": []any{}},
			}},
			map[string]any{"label": "Responses", "path": []any{"Responses"}, "at": "Responses", "count": 1, "due": 1, "children": []any{}},
		}},
		due: map[string]any{"due": 3, "low": 0, "items": []any{
			map[string]any{"ref": "vq:1", "text": "The words themselves.", "from": "A Book", "chapter": "Chapter 2", "author": "An Author", "page": 41,
				"source": "koreader", "source_label": "Reader quotes"},
			map[string]any{"ref": "vq:2", "text": "ignored for a prompt card", "front": "What is the cue?", "back": "The answer.", "shape": "qa", "source": "responses"},
			// A Words card from an Obsidian note, in the shape vision gives it: one plain card whose text holds the
			// word and its definition, no front/back, and the note's category and subcategory as book and chapter.
			map[string]any{"ref": "obsidian:w1", "text": "tessera\na small tile used in a mosaic", "from": "Words", "chapter": "Mosaics",
				"read_only": "SR/Categories/Words/Mosaics.md", "source": "obsidian", "source_label": "Obsidian Cards"},
			map[string]any{"text": "no ref, so no card"},
		}},
		grade: map[string]any{"ref": "vq:1", "due_on": "2026-12-20", "reps": 2},
		browse: map[string]any{"total": 4, "offset": 0, "limit": 50, "items": []any{
			map[string]any{"ref": "vq:1", "text": "The words themselves.", "from": "A Book", "chapter": "Chapter 2", "author": "An Author", "page": 41,
				"source": "koreader", "source_label": "Reader quotes", "due_on": "2026-12-30"},
			map[string]any{"ref": "vq:2", "text": "ignored for a prompt card", "front": "What is the cue?", "back": "The answer.", "shape": "qa", "source": "responses"},
			map[string]any{"ref": "obsidian:w1", "text": "tessera\na small tile used in a mosaic", "from": "Words", "chapter": "Mosaics",
				"source": "obsidian", "source_label": "Obsidian Cards"},
			map[string]any{"text": "no ref, so no card"},
		}},
	}
}

// visionRequest calls one endpoint with the paired device's token (blank = none).
func visionRequest(t *testing.T, a *app, h http.HandlerFunc, method, target, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body.String())
	}
	return v
}

// Without a paired token no endpoint answers, and vision is never asked: a card deck is the
// owner's memory, and this path has no session to fall back on.
func TestVisionEndpointsRefuseARequestWithoutAToken(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, good, _ := pairedDevice(t, a)

	cases := []struct {
		name   string
		h      http.HandlerFunc
		method string
		target string
		body   string
	}{
		{"tree", a.serveVisionTree, http.MethodGet, "/api/vision/tree", ""},
		{"due", a.serveVisionDue, http.MethodGet, "/api/vision/due", ""},
		{"cards", a.serveVisionCards, http.MethodGet, "/api/vision/cards", ""},
		{"grade", a.serveVisionGrade, http.MethodPost, "/api/vision/grade", `{"id":"vq:1","grade":"good"}`},
	}
	for _, c := range cases {
		for label, token := range map[string]string{"none": "", "wrong": "kor_" + strings.Repeat("x", 40)} {
			rec := visionRequest(t, a, c.h, c.method, c.target, token, c.body)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %s token: status %d, want 401", c.name, label, rec.Code)
			}
		}
		// The device's other spelling of the token is accepted exactly as /api/ingest accepts it.
		r := httptest.NewRequest(c.method, c.target, strings.NewReader(c.body))
		r.Header.Set("X-KOReader-Token", good)
		rec := httptest.NewRecorder()
		c.h(rec, r)
		if rec.Code != http.StatusOK {
			t.Errorf("%s with X-KOReader-Token: status %d, want 200: %s", c.name, rec.Code, rec.Body.String())
		}
	}
	if n := fv.count(); n != len(cases) {
		t.Errorf("vision was called %d times, want %d (only the three valid-token requests)", n, len(cases))
	}
}

// A request with the wrong verb is refused before anything is called.
func TestVisionEndpointsRefuseTheWrongMethod(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, _ := pairedDevice(t, a)
	if rec := visionRequest(t, a, a.serveVisionGrade, http.MethodGet, "/api/vision/grade", token, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET grade: %d, want 405", rec.Code)
	}
	if rec := visionRequest(t, a, a.serveVisionDue, http.MethodPost, "/api/vision/due", token, "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST due: %d, want 405", rec.Code)
	}
	if fv.count() != 0 {
		t.Errorf("vision was called on a refused request")
	}
}

// The tree is flattened in display order with each row's depth, name, due count and `at`, and
// is asked for as the person who paired.
func TestVisionTreeIsFlatRowsWithDepthAndDue(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, tk := pairedDevice(t, a)

	rec := visionRequest(t, a, a.serveVisionTree, http.MethodGet, "/api/vision/tree", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got := decode[treeReply](t, rec)
	want := []treeRow{
		{At: "Reader quotes", Name: "Reader quotes", Path: []string{"Reader quotes"}, Depth: 0, Due: 2, Count: 4},
		{At: "Reader quotes/A Book", Name: "A Book", Path: []string{"Reader quotes", "A Book"}, Depth: 1, Due: 2, Count: 4},
		{At: "Responses", Name: "Responses", Path: []string{"Responses"}, Depth: 0, Due: 1, Count: 1},
	}
	if len(got.Nodes) != len(want) {
		t.Fatalf("nodes = %+v, want %+v", got.Nodes, want)
	}
	for i := range want {
		g, w := got.Nodes[i], want[i]
		if g.At != w.At || g.Name != w.Name || g.Depth != w.Depth || g.Due != w.Due || g.Count != w.Count || strings.Join(g.Path, "/") != strings.Join(w.Path, "/") {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
	}
	if !got.OK || got.Due != 3 || got.Count != 5 {
		t.Errorf("ok=%v due=%d count=%d, want true 3 5", got.OK, got.Due, got.Count)
	}
	if c := fv.last(); c.capability != capVisionReviewTree || c.caller != tk.Subject {
		t.Errorf("vision call = %s as %q, want %s as %q", c.capability, c.caller, capVisionReviewTree, tk.Subject)
	}
}

// `at` goes to vision untouched and limit is bounded; a plain card is its words first and its
// source on request, a prompt card keeps its own front and back, and an item with no id is not
// a card the device could grade.
func TestVisionDueForwardsAtAndShapesCards(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, _ := pairedDevice(t, a)

	rec := visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due?at=Reader+quotes%2FA+Book&limit=5", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	c := fv.last()
	if c.capability != capVisionReviewDue || c.args["at"] != "Reader quotes/A Book" || c.args["limit"] != 5 {
		t.Errorf("vision call = %s %v, want due with at=\"Reader quotes/A Book\" limit=5", c.capability, c.args)
	}
	got := decode[dueReply](t, rec)
	if len(got.Cards) != 3 || got.Due != 3 {
		t.Fatalf("cards = %+v due=%d, want 3 cards and due 3", got.Cards, got.Due)
	}
	plain, prompt, words := got.Cards[0], got.Cards[1], got.Cards[2]
	// A plain card is its words, whole; where it is from is the source line, never an answer to reveal.
	if plain.ID != "vq:1" || plain.Front != "The words themselves." || plain.Back != "" || plain.From != "A Book · Chapter 2 · An Author · page 41" || plain.Kind != "Reader quotes" {
		t.Errorf("plain card = %+v", plain)
	}
	if prompt.ID != "vq:2" || prompt.Front != "What is the cue?" || prompt.Back != "The answer." || prompt.Shape != "qa" {
		t.Errorf("prompt card = %+v", prompt)
	}
	// A Words card: the word AND the definition are the front, nothing is hidden behind Show answer, and the
	// category path is only the source line.
	if words.ID != "obsidian:w1" || words.Front != "tessera\na small tile used in a mosaic" || words.Back != "" ||
		words.From != "Words · Mosaics" || words.Kind != "Obsidian Cards" || words.Shape != "" {
		t.Errorf("Words card = %+v", words)
	}

	// No `at`, no limit: the whole deck at the default size, and `at` is not sent at all.
	visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due", token, "")
	if c := fv.last(); c.args["limit"] != dueDefaultLimit {
		t.Errorf("default limit = %v, want %d", c.args["limit"], dueDefaultLimit)
	} else if _, has := c.args["at"]; has {
		t.Errorf("at was sent with no category chosen: %v", c.args)
	}
	visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due?limit=99999", token, "")
	if c := fv.last(); c.args["limit"] != dueMaxLimit {
		t.Errorf("limit 99999 reached vision as %v, want %d", c.args["limit"], dueMaxLimit)
	}
	if rec := visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due?limit=abc", token, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("limit=abc: %d, want 400", rec.Code)
	}
}

// A grade reaches vision.review.grade with the card's id as `ref` and the grade word, as the
// person; nothing outside forgot, hard, good, easy is forwarded.
func TestVisionGradeForwardsTheIDAndGrade(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, tk := pairedDevice(t, a)

	rec := visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"Hard"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	c := fv.last()
	if c.capability != capVisionReviewGrade || c.args["ref"] != "vq:1" || c.args["grade"] != "hard" || c.caller != tk.Subject {
		t.Errorf("vision call = %s %v as %q, want grade ref=vq:1 grade=hard as %q", c.capability, c.args, c.caller, tk.Subject)
	}
	if got := decode[gradeReply](t, rec); !got.OK || got.DueOn != "2026-12-20" {
		t.Errorf("reply = %+v, want ok with due_on 2026-12-20", got)
	}

	before := fv.count()
	for _, body := range []string{`{"id":"vq:1","grade":"meh"}`, `{"grade":"good"}`, `{"id":"vq:1"}`, `not json`} {
		if rec := visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %s: %d, want 400", body, rec.Code)
		}
	}
	if fv.count() != before {
		t.Errorf("a malformed grade reached vision")
	}
}

// A peer error is an error the device can show, with a non-200 status and a sentence: never an
// empty tree or deck, and a grade that failed says so (the device keeps the card on screen).
func TestVisionPeerErrorsSurface(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	fv.fail = fmt.Errorf("vision is down")
	a.vision = fv
	_, token, _ := pairedDevice(t, a)

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"tree":  visionRequest(t, a, a.serveVisionTree, http.MethodGet, "/api/vision/tree", token, ""),
		"due":   visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due", token, ""),
		"grade": visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"good"}`),
	} {
		if rec.Code == http.StatusOK {
			t.Errorf("%s: a peer error answered 200: %s", name, rec.Body.String())
			continue
		}
		got := decode[visionReply](t, rec)
		if got.OK || !strings.Contains(got.Message, "vision is down") {
			t.Errorf("%s: reply = %+v, want ok=false and the peer's reason", name, got)
		}
	}

	// An {error: ...} answer from a peer that does not turn it into an error is still an error.
	fv.fail = nil
	fv.due = map[string]any{"error": "could not read your memories", "body": "could not read your memories"}
	rec := visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due", token, "")
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "could not read your memories") {
		t.Errorf("an error body became %d %s, want a non-200 with the reason", rec.Code, rec.Body.String())
	}

	// No vision peer at all is a 503, not a deck.
	a.vision = nil
	if rec := visionRequest(t, a, a.serveVisionTree, http.MethodGet, "/api/vision/tree", token, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no vision: %d, want 503", rec.Code)
	}
}

// How a card is split, as the web review and the Android app split it: a card with BOTH a prompt and
// an answer is prompt-then-answer; anything else is plain, drawn whole, and has no Back, whatever its
// category path is. The path is never the answer (owner, 13 Dec: a Words card showed "Show answer",
// and it revealed only its category and subcategory).
func TestDueItemSplitFollowsWebAndAndroid(t *testing.T) {
	cases := []struct {
		name                           string
		it                             dueItem
		front, back, from, note, shape string
		ok                             bool
	}{
		{"words card is plain, whole", dueItem{Ref: "obsidian:a", Text: "lintel\nthe beam over a door", From: "Words", Chapter: "Building"},
			"lintel\nthe beam over a door", "", "Words · Building", "", "", true},
		{"category alone, no subcategory", dueItem{Ref: "obsidian:b", Text: "tenon\nthe tongue of a joint", From: "Words"},
			"tenon\nthe tongue of a joint", "", "Words", "", "", true},
		{"no source at all", dueItem{Ref: "vq:c", Text: "just words"}, "just words", "", "", "", "", true},
		{"prompt and answer", dueItem{Ref: "obsidian:d", Text: "q → a", Front: "q?", Back: "a.", From: "Rules", Shape: "qa"},
			"q?", "a.", "Rules", "", "qa", true},
		{"a front with no back is plain: nothing to reveal", dueItem{Ref: "obsidian:e", Text: "whole text", Front: "half"},
			"whole text", "", "", "", "", true},
		{"a back with no front is plain", dueItem{Ref: "obsidian:f", Text: "whole text", Back: "half"},
			"whole text", "", "", "", "", true},
		{"the note rides under the words", dueItem{Ref: "vq:g", Text: "quoted", Note: "my note", From: "A Book", Page: 7},
			"quoted", "", "A Book · page 7", "my note", "", true},
		{"a note that repeats the words is dropped", dueItem{Ref: "vq:h", Text: "same", Note: "same"}, "same", "", "", "", "", true},
		{"no ref is no card", dueItem{Text: "x"}, "", "", "", "", "", false},
		{"no words is no card", dueItem{Ref: "vq:i", Text: "  "}, "", "", "", "", "", false},
	}
	for _, c := range cases {
		got, ok := c.it.card()
		if ok != c.ok {
			t.Errorf("%s: ok = %v, want %v", c.name, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.Front != c.front || got.Back != c.back || got.From != c.from || got.Note != c.note || got.Shape != c.shape {
			t.Errorf("%s: card = front %q back %q from %q note %q shape %q; want %q %q %q %q %q",
				c.name, got.Front, got.Back, got.From, got.Note, got.Shape, c.front, c.back, c.from, c.note, c.shape)
		}
	}
}

// The device keeps the days ahead: `through` reaches vision as given, a day that is not a day is
// refused, and each card carries vision's due_on and the path the tree draws it at, so a stored
// deck can be narrowed to a category with no network.
func TestVisionDueForwardsThroughAndCarriesDueOnAndPath(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	fv.due = map[string]any{"due": 1, "low": 0, "today": "2026-12-13", "items": []any{
		map[string]any{"ref": "obsidian:w1", "text": "tessera\na small tile", "from": "Words", "chapter": "Mosaics", "due_on": "2026-12-15",
			"source": "obsidian", "source_label": "Obsidian Cards"},
		map[string]any{"ref": "koreader:q1", "text": "quoted", "from": "A Book", "chapter": "Ch 2", "due_on": "2026-12-13",
			"source": "koreader", "source_label": "Reader Quotes"},
		map[string]any{"ref": "vq:t1", "text": "typed", "from": "", "due_on": ""},
		map[string]any{"ref": "vq:t2", "text": "typed with a book", "from": "Some Book"},
	}}
	a.vision = fv
	_, token, _ := pairedDevice(t, a)

	rec := visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due?through=2026-12-20&limit=400", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if c := fv.last(); c.args["through"] != "2026-12-20" || c.args["limit"] != 400 {
		t.Errorf("vision args = %v, want through=2026-12-20 limit=400", c.args)
	}
	got := decode[dueReply](t, rec)
	if got.Today != "2026-12-13" || len(got.Cards) != 4 {
		t.Fatalf("today=%q cards=%d, want 2026-12-13 and 4", got.Today, len(got.Cards))
	}
	wantPath := []string{
		"Obsidian Cards/Words/Mosaics", // an Obsidian card's subcategory is a level of its own
		"Reader Quotes/A Book",         // any other kind stops at the book
		"Typed quotes",                 // a typed quote with no book
		"Typed quotes/Some Book",
	}
	wantDue := []string{"2026-12-15", "2026-12-13", "", ""}
	for i, c := range got.Cards {
		if strings.Join(c.Path, "/") != wantPath[i] || c.DueOn != wantDue[i] {
			t.Errorf("card %d: path %q due_on %q, want %q %q", i, strings.Join(c.Path, "/"), c.DueOn, wantPath[i], wantDue[i])
		}
	}

	before := fv.count()
	for _, q := range []string{"through=tomorrow", "through=2026-13-40", "through=2026-12-20T10:00:00Z"} {
		if rec := visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due?"+q, token, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, rec.Code)
		}
	}
	if fv.count() != before {
		t.Errorf("a bad through reached vision")
	}
	// No through: the argument is not sent at all.
	visionRequest(t, a, a.serveVisionDue, http.MethodGet, "/api/vision/due", token, "")
	if _, has := fv.last().args["through"]; has {
		t.Errorf("through was sent with none asked for: %v", fv.last().args)
	}
}

// A buffered grade carries the time it was given. reviewed_at reaches vision as sent, a value that
// is not a time with an offset is refused before vision is asked, and without one nothing is sent.
// Vision's duplicate and stale answers come back to the device, which counts both as delivered.
func TestVisionGradeForwardsReviewedAtAndReportsDuplicateAndStale(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, _ := pairedDevice(t, a)

	const at = "2026-12-10T21:04:05+01:00"
	rec := visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"easy","reviewed_at":"`+at+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if c := fv.last(); c.args["reviewed_at"] != at || c.args["ref"] != "vq:1" || c.args["grade"] != "easy" {
		t.Errorf("vision args = %v, want ref vq:1 easy reviewed_at %s", c.args, at)
	}
	if g := decode[gradeReply](t, rec); g.Duplicate || g.Stale {
		t.Errorf("a plain grade reported %+v", g)
	}

	visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"easy"}`)
	if _, has := fv.last().args["reviewed_at"]; has {
		t.Errorf("reviewed_at was sent with none given: %v", fv.last().args)
	}

	before := fv.count()
	for _, bad := range []string{"yesterday", "2026-12-10", "2026-12-10 21:04:05", "2026-12-10T21:04:05"} {
		if rec := visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"easy","reviewed_at":"`+bad+`"}`); rec.Code != http.StatusBadRequest {
			t.Errorf("reviewed_at %q: %d, want 400", bad, rec.Code)
		}
	}
	if fv.count() != before {
		t.Errorf("a bad reviewed_at reached vision")
	}

	for name, want := range map[string]gradeReply{
		"duplicate": {Duplicate: true},
		"stale":     {Stale: true},
	} {
		fv.grade = map[string]any{"ref": "vq:1", "due_on": "2026-12-20", name: true}
		rec := visionRequest(t, a, a.serveVisionGrade, http.MethodPost, "/api/vision/grade", token, `{"id":"vq:1","grade":"good","reviewed_at":"`+at+`"}`)
		got := decode[gradeReply](t, rec)
		if rec.Code != http.StatusOK || !got.OK || got.Duplicate != want.Duplicate || got.Stale != want.Stale {
			t.Errorf("%s: %d %+v, want ok with duplicate=%v stale=%v", name, rec.Code, got, want.Duplicate, want.Stale)
		}
	}
}

// Browsing: /api/vision/cards forwards the category (as `path`, or `at`), the page and nothing else, as the person; its cards
// are the due deck's shape (plain, prompt and Words cards); and it never calls anything that could change a schedule.
func TestVisionCardsForwardsThePageAndShapesCards(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, tk := pairedDevice(t, a)

	rec := visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards?path=Reader+quotes%2FA+Book&limit=2&offset=4", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	c := fv.last()
	if c.capability != capVisionReviewBrowse || c.caller != tk.Subject || c.args["at"] != "Reader quotes/A Book" || c.args["limit"] != 2 || c.args["offset"] != 4 {
		t.Errorf("vision call = %s as %q %v", c.capability, c.caller, c.args)
	}
	got := decode[cardsReply](t, rec)
	if !got.OK || got.Total != 4 || got.Offset != 4 || got.Limit != 2 || len(got.Cards) != 3 {
		t.Fatalf("reply = %+v, want ok, total 4, offset 4, limit 2 and 3 cards (the one with no id is dropped)", got)
	}
	plain, prompt, words := got.Cards[0], got.Cards[1], got.Cards[2]
	if plain.ID != "vq:1" || plain.Front != "The words themselves." || plain.Back != "" || plain.DueOn != "2026-12-30" ||
		strings.Join(plain.Path, "/") != "Reader quotes/A Book" {
		t.Errorf("plain card = %+v", plain)
	}
	if prompt.Front != "What is the cue?" || prompt.Back != "The answer." || prompt.Shape != "qa" {
		t.Errorf("prompt card = %+v", prompt)
	}
	if words.Front != "tessera\na small tile used in a mosaic" || words.Back != "" || words.From != "Words · Mosaics" ||
		strings.Join(words.Path, "/") != "Obsidian Cards/Words/Mosaics" {
		t.Errorf("Words card = %+v", words)
	}

	// `at` is accepted as the same thing; no path means every category (nothing is sent), the default page, a bounded page.
	visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards?at=Responses", token, "")
	if c := fv.last(); c.args["at"] != "Responses" {
		t.Errorf("at alias: %v", c.args)
	}
	visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards", token, "")
	if c := fv.last(); c.args["limit"] != browseDefaultLimit || c.args["offset"] != 0 {
		t.Errorf("defaults: %v", c.args)
	} else if _, has := c.args["at"]; has {
		t.Errorf("at was sent with no category: %v", c.args)
	}
	visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards?limit=99999", token, "")
	if c := fv.last(); c.args["limit"] != browseMaxLimit {
		t.Errorf("limit 99999 reached vision as %v, want %d", c.args["limit"], browseMaxLimit)
	}
	for _, bad := range []string{"limit=abc", "limit=0", "offset=-1", "offset=x"} {
		if rec := visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards?"+bad, token, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, rec.Code)
		}
	}
	// Reading only: every call made was the browse capability, never a grade.
	for _, call := range fv.calls {
		if call.capability != capVisionReviewBrowse {
			t.Errorf("browsing called %s", call.capability)
		}
	}
}

// Browse failures are errors the device can show, never an empty category; and the verb and token are checked first.
func TestVisionCardsErrorsSurface(t *testing.T) {
	a := testApp()
	fv := newReviewVision()
	a.vision = fv
	_, token, _ := pairedDevice(t, a)
	if rec := visionRequest(t, a, a.serveVisionCards, http.MethodPost, "/api/vision/cards", token, "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST cards: %d, want 405", rec.Code)
	}
	if rec := visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", rec.Code)
	}
	if fv.count() != 0 {
		t.Errorf("vision was called on a refused request")
	}
	fv.fail = fmt.Errorf("vision is down")
	rec := visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards?path=Responses", token, "")
	if rec.Code == http.StatusOK || !strings.Contains(decode[visionReply](t, rec).Message, "vision is down") {
		t.Errorf("a peer error became %d %s", rec.Code, rec.Body.String())
	}
	fv.fail = nil
	fv.browse = map[string]any{"error": "could not read your memories", "body": "could not read your memories"}
	rec = visionRequest(t, a, a.serveVisionCards, http.MethodGet, "/api/vision/cards", token, "")
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "could not read your memories") {
		t.Errorf("an error body became %d %s", rec.Code, rec.Body.String())
	}
}
