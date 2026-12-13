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
			map[string]any{"label": "Reader quotes", "at": "Reader quotes", "count": 4, "due": 2, "children": []any{
				map[string]any{"label": "A Book", "at": "Reader quotes/A Book", "count": 4, "due": 2, "children": []any{}},
			}},
			map[string]any{"label": "Responses", "at": "Responses", "count": 1, "due": 1, "children": []any{}},
		}},
		due: map[string]any{"due": 2, "low": 0, "items": []any{
			map[string]any{"ref": "vq:1", "text": "The words themselves.", "from": "A Book", "chapter": "Chapter 2", "author": "An Author", "page": 41,
				"source": "koreader", "source_label": "Reader quotes"},
			map[string]any{"ref": "vq:2", "text": "ignored for a prompt card", "front": "What is the cue?", "back": "The answer.", "shape": "qa", "source": "responses"},
			map[string]any{"text": "no ref, so no card"},
		}},
		grade: map[string]any{"ref": "vq:1", "due_on": "2026-12-20", "reps": 2},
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
		{At: "Reader quotes", Name: "Reader quotes", Depth: 0, Due: 2, Count: 4},
		{At: "Reader quotes/A Book", Name: "A Book", Depth: 1, Due: 2, Count: 4},
		{At: "Responses", Name: "Responses", Depth: 0, Due: 1, Count: 1},
	}
	if len(got.Nodes) != len(want) {
		t.Fatalf("nodes = %+v, want %+v", got.Nodes, want)
	}
	for i := range want {
		if got.Nodes[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got.Nodes[i], want[i])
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
	if len(got.Cards) != 2 || got.Due != 2 {
		t.Fatalf("cards = %+v due=%d, want 2 cards and due 2", got.Cards, got.Due)
	}
	plain, prompt := got.Cards[0], got.Cards[1]
	if plain.ID != "vq:1" || plain.Front != "The words themselves." || plain.Back != "A Book · Chapter 2 · An Author · page 41" || plain.Kind != "Reader quotes" {
		t.Errorf("plain card = %+v", plain)
	}
	if prompt.ID != "vq:2" || prompt.Front != "What is the cue?" || prompt.Back != "The answer." || prompt.Shape != "qa" {
		t.Errorf("prompt card = %+v", prompt)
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
