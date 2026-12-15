package main

// visioncards.go — reviewing vision's spaced-repetition cards from the e-reader.
//
// The device has no web session, only the bearer token pairing issued, so these endpoints sit
// beside /api/ingest and authenticate exactly as it does (bearerToken, deviceForToken: the
// Authorization header or X-KOReader-Token). The token names the person who paired the reader;
// every call below is made to vision AS that person (the same visionPeer annotate.go uses), so
// vision's own rules — what is due, what is Out of the queue, how a grade moves the schedule —
// are the only rules. This plug keeps nothing: no deck, no queued grade.
//
//	GET  /api/vision/tree                      → vision.review.tree, flattened to rows the device can list
//	GET  /api/vision/due?at=&limit=&through=   → vision.review.due, as cards with a front and a back
//	GET  /api/vision/cards?path=&limit=&offset= → vision.review.browse, a page of one category's cards, due or not
//	POST /api/vision/grade {id, grade, reviewed_at} → vision.review.grade
//
// The device keeps a deck (the cards due through a day some days ahead) and a buffer of grades,
// so it can review with no network and report the grades, each stamped with when it was given,
// when it next connects. `through` and `reviewed_at` are how it asks vision for that deck and
// tells vision which day a late grade belongs to; `duplicate` and `stale` are vision's answers
// to a grade it already holds or one a later review has overtaken. Both mean "delivered".
//
// /api/vision/cards is for BROWSING: the cards of a category whether or not they are due, for the device to
// read and page through (and to keep a bounded copy of, so browsing works offline). It reads and nothing
// more: no grade, no queue, no schedule moves, and the device draws it with no grade controls. Vision decides
// what is in it (the cards its tree counts: inactive, suspended and Out of the queue are left out), and each
// category's "count" in /api/vision/tree is the `total` of browsing it.
//
// A peer error is a JSON error with a non-200 status, never an empty list: a deck that failed to
// load must not read as "nothing due".

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	capVisionReviewTree   = "vision.review.tree"
	capVisionReviewDue    = "vision.review.due"
	capVisionReviewGrade  = "vision.review.grade"
	capVisionReviewBrowse = "vision.review.browse"

	// visionCallTimeout bounds one call to vision; the device is waiting on it.
	visionCallTimeout = 10 * time.Second
	// dueDefaultLimit and dueMaxLimit bound a deck: an e-reader holds the list in memory. The cap
	// is higher than a day's reviewing needs because the device also asks for the days ahead.
	dueDefaultLimit = 30
	dueMaxLimit     = 500

	// browseDefaultLimit and browseMaxLimit bound one page of /api/vision/cards (vision's own page bounds).
	browseDefaultLimit = 50
	browseMaxLimit     = 200
)

// reviewGrades are vision.review.grade's four answers, the set and order the phone and the web offer.
var reviewGrades = []string{"forgot", "hard", "good", "easy"}

// visionReply is what every /api/vision answer carries; Message is set on failure and is shown
// on the device, so it is a sentence.
type visionReply struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// treeRow is one category as a row of the device's list, in display order.
type treeRow struct {
	At    string   `json:"at"`
	Name  string   `json:"name"`
	Path  []string `json:"path"`
	Depth int      `json:"depth"`
	Due   int      `json:"due"`
	Count int      `json:"count"`
}

type treeReply struct {
	visionReply
	Nodes []treeRow `json:"nodes"`
	Due   int       `json:"due"`
	Count int       `json:"count"`
}

// card is one card as the device draws it: the front first, the back on request. A card with
// no back (a plain card, such as a Words card) has nothing to reveal and goes straight to the
// grade buttons.
type card struct {
	ID    string `json:"id"`
	Front string `json:"front"`
	Back  string `json:"back"`
	Text  string `json:"text"`
	Kind  string `json:"kind"`
	Shape string `json:"shape,omitempty"`
	// From is where the card is from, drawn as a small line on the front; it is never the answer.
	From string `json:"from,omitempty"`
	// Note is the person's own note on a plain card, drawn under its words.
	Note string `json:"note,omitempty"`
	// DueOn is when vision next has the card due (YYYY-MM-DD; empty for a card never reviewed, which is
	// due now). The device keeps the days ahead and shows only what is due by ITS today when offline.
	DueOn string `json:"due_on,omitempty"`
	// Path is where the card sits in the category tree (kind, book or category, subcategory), the same
	// names the tree rows carry, so the device can narrow a stored deck to a category with no network.
	Path []string `json:"path"`
}

type dueReply struct {
	visionReply
	Cards []card `json:"cards"`
	Due   int    `json:"due"`
	Low   int    `json:"low"`
	// Today is the day vision counts due against, in the person's own timezone.
	Today string `json:"today,omitempty"`
}

type cardsReply struct {
	visionReply
	Cards []card `json:"cards"`
	// Total is how many cards are at or under the category, whatever the page; Offset and Limit echo the page.
	Total  int `json:"total"`
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

type gradeRequest struct {
	ID    string `json:"id"`
	Ref   string `json:"ref"`
	Grade string `json:"grade"`
	// ReviewedAt is when the person gave the grade, as the device's clock read it, with its UTC
	// offset (RFC 3339). Empty means now. Vision files the review under that day.
	ReviewedAt string `json:"reviewed_at"`
}

type gradeReply struct {
	visionReply
	DueOn string `json:"due_on,omitempty"`
	// Duplicate: vision already holds this very grade (a resend). Stale: a later review of the
	// card has overtaken it, so it was filed in the history but did not move the schedule.
	// Either way the grade is delivered, and the device may drop it.
	Duplicate bool `json:"duplicate,omitempty"`
	Stale     bool `json:"stale,omitempty"`
}

// visionCaller authenticates a device request and names the person to call vision as. It
// writes the refusal itself and reports false.
func (a *app) visionCaller(w http.ResponseWriter, r *http.Request, method string) (string, bool) {
	if r.Method != method {
		writeJSON(w, http.StatusMethodNotAllowed, visionReply{Message: method + " only"})
		return "", false
	}
	dev, tk, ok := a.deviceForToken(r.Context(), bearerToken(r))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, visionReply{
			Message: "this device is not paired, or its access has been revoked — pair it again from the Devices page"})
		return "", false
	}
	caller := strings.TrimSpace(tk.Subject)
	if caller == "" {
		caller = strings.TrimSpace(dev.Account)
	}
	if caller == "" {
		writeJSON(w, http.StatusUnauthorized, visionReply{Message: "this device is not tied to a person — pair it again"})
		return "", false
	}
	if a.vision == nil {
		writeJSON(w, http.StatusServiceUnavailable, visionReply{Message: "Vision is not connected"})
		return "", false
	}
	return caller, true
}

// callVision asks vision as the person and turns any failure into the device's error answer.
func (a *app) callVision(w http.ResponseWriter, r *http.Request, caller, capability string, args map[string]any) (map[string]any, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), visionCallTimeout)
	defer cancel()
	meta, err := a.vision.Call(ctx, a.visionJID(), capability, caller, args)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: "Vision did not answer: " + err.Error()})
		return nil, false
	}
	// A capability can answer {error: ...} with a transport success; the runtime peer turns that
	// into an error already, but a different peer must not turn it into an empty deck.
	if e, _ := meta["error"].(string); strings.TrimSpace(e) != "" {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: "Vision did not answer: " + e})
		return nil, false
	}
	return meta, true
}

// serveVisionTree answers the category tree as a flat list, each row with its depth.
func (a *app) serveVisionTree(w http.ResponseWriter, r *http.Request) {
	caller, ok := a.visionCaller(w, r, http.MethodGet)
	if !ok {
		return
	}
	meta, ok := a.callVision(w, r, caller, capVisionReviewTree, map[string]any{})
	if !ok {
		return
	}
	var tree struct {
		Nodes []treeNodeIn `json:"nodes"`
		Due   int          `json:"due"`
		Count int          `json:"count"`
	}
	if err := reshape(meta, &tree); err != nil {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: "Vision's category list could not be read"})
		return
	}
	out := treeReply{visionReply: visionReply{OK: true}, Nodes: []treeRow{}, Due: tree.Due, Count: tree.Count}
	var walk func(list []treeNodeIn, depth int)
	walk = func(list []treeNodeIn, depth int) {
		for _, n := range list {
			name := strings.TrimSpace(n.Label)
			if name == "" {
				name = "(untitled)"
			}
			out.Nodes = append(out.Nodes, treeRow{At: n.At, Name: name, Path: n.Path, Depth: depth, Due: n.Due, Count: n.Count})
			walk(n.Children, depth+1)
		}
	}
	walk(tree.Nodes, 0)
	writeJSON(w, http.StatusOK, out)
}

// treeNodeIn is a node of vision.review.tree's answer.
type treeNodeIn struct {
	Label    string       `json:"label"`
	Path     []string     `json:"path"`
	At       string       `json:"at"`
	Count    int          `json:"count"`
	Due      int          `json:"due"`
	Children []treeNodeIn `json:"children"`
}

// serveVisionDue answers the cards due now, at or under one category when `at` is given.
func (a *app) serveVisionDue(w http.ResponseWriter, r *http.Request) {
	caller, ok := a.visionCaller(w, r, http.MethodGet)
	if !ok {
		return
	}
	limit := dueDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, visionReply{Message: "limit must be a whole number above zero"})
			return
		}
		limit = min(n, dueMaxLimit)
	}
	args := map[string]any{"limit": limit}
	if at := strings.TrimSpace(r.URL.Query().Get("at")); at != "" {
		args["at"] = at
	}
	if through := strings.TrimSpace(r.URL.Query().Get("through")); through != "" {
		if _, err := time.Parse("2006-01-02", through); err != nil {
			writeJSON(w, http.StatusBadRequest, visionReply{Message: "through must be a day, YYYY-MM-DD"})
			return
		}
		args["through"] = through
	}
	meta, ok := a.callVision(w, r, caller, capVisionReviewDue, args)
	if !ok {
		return
	}
	var due struct {
		Items []dueItem `json:"items"`
		Due   int       `json:"due"`
		Low   int       `json:"low"`
		Today string    `json:"today"`
	}
	if err := reshape(meta, &due); err != nil {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: "Vision's cards could not be read"})
		return
	}
	out := dueReply{visionReply: visionReply{OK: true}, Cards: []card{}, Due: due.Due, Low: due.Low, Today: due.Today}
	for _, it := range due.Items {
		if c, ok := it.card(); ok {
			out.Cards = append(out.Cards, c)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// serveVisionCards answers one page of a category's cards, due or not. `path` is a category's `at` from the tree
// (empty: every category). It only reads.
func (a *app) serveVisionCards(w http.ResponseWriter, r *http.Request) {
	caller, ok := a.visionCaller(w, r, http.MethodGet)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, offset := browseDefaultLimit, 0
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, visionReply{Message: "limit must be a whole number above zero"})
			return
		}
		limit = min(n, browseMaxLimit)
	}
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, visionReply{Message: "offset must be a whole number, zero or more"})
			return
		}
		offset = n
	}
	args := map[string]any{"limit": limit, "offset": offset}
	if at := strings.TrimSpace(firstNonEmptyStr(q.Get("path"), q.Get("at"))); at != "" {
		args["at"] = at
	}
	meta, ok := a.callVision(w, r, caller, capVisionReviewBrowse, args)
	if !ok {
		return
	}
	var page struct {
		Items []dueItem `json:"items"`
		Total int       `json:"total"`
	}
	if err := reshape(meta, &page); err != nil {
		writeJSON(w, http.StatusBadGateway, visionReply{Message: "Vision's cards could not be read"})
		return
	}
	out := cardsReply{visionReply: visionReply{OK: true}, Cards: []card{}, Total: page.Total, Offset: offset, Limit: limit}
	for _, it := range page.Items {
		if c, ok := it.card(); ok {
			out.Cards = append(out.Cards, c)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// dueItem is the part of a vision quote item the device draws.
type dueItem struct {
	Ref         string `json:"ref"`
	Text        string `json:"text"`
	Note        string `json:"note"`
	From        string `json:"from"`
	Author      string `json:"author"`
	Chapter     string `json:"chapter"`
	Page        int    `json:"page"`
	Source      string `json:"source"`
	SourceLabel string `json:"source_label"`
	Front       string `json:"front"`
	Back        string `json:"back"`
	Shape       string `json:"shape"`
	DueOn       string `json:"due_on"`
}

// card makes the device's card, split the way the web review and the Android app split it.
//
// Both draw a card with BOTH a prompt and an answer (vision's Front and Back, quotebrowser's Shaped)
// as the prompt alone, then "Show answer", then the answer. Every other card is plain, and is drawn
// whole: its words, its note, and where it is from as a muted line under them, with the grades at
// once. A Words card from an Obsidian note is a plain card (the word and its definition are one card's
// text), so it has no answer to reveal; its category and subcategory are the source line, and that
// line is never the answer. So a card here has a Back only when vision gave it one.
func (it dueItem) card() (card, bool) {
	if strings.TrimSpace(it.Ref) == "" {
		return card{}, false
	}
	c := card{ID: it.Ref, Text: strings.TrimSpace(it.Text), Shape: it.Shape, Kind: firstNonEmptyStr(it.SourceLabel, it.Source),
		From: it.sourceLine(), DueOn: strings.TrimSpace(it.DueOn), Path: it.treePath()}
	front, back := strings.TrimSpace(it.Front), strings.TrimSpace(it.Back)
	if front != "" && back != "" {
		c.Front, c.Back = front, back
		return c, true
	}
	c.Front, c.Note = c.Text, strings.TrimSpace(it.Note)
	if c.Note == c.Text {
		c.Note = ""
	}
	return c, c.Front != ""
}

// treePath is where the card sits in vision's category tree, rebuilt from the same fields vision's
// memoryTreePath reads: the kind of card (its source label, "Typed quotes" for a typed quote), then
// the book or Obsidian category, then, for an Obsidian note, its subcategory.
func (it dueItem) treePath() []string {
	top := strings.TrimSpace(it.SourceLabel)
	if top == "" {
		top = "Typed quotes"
	}
	path := []string{top}
	if book := strings.TrimSpace(it.From); book != "" {
		path = append(path, book)
		if it.Source == "obsidian" {
			if sub := strings.TrimSpace(it.Chapter); sub != "" {
				path = append(path, sub)
			}
		}
	}
	return path
}

// sourceLine is where a card is from, as the muted line under its words: book, chapter and author
// (for an Obsidian card, its category and subcategory), then the page.
func (it dueItem) sourceLine() string {
	var parts []string
	for _, p := range []string{it.From, it.Chapter, it.Author} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if it.Page > 0 {
		parts = append(parts, "page "+strconv.Itoa(it.Page))
	}
	return strings.Join(parts, " · ")
}

func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// serveVisionGrade forwards one grade. It is not retried or kept here: the device keeps the card
// on screen until vision has stored the grade.
func (a *app) serveVisionGrade(w http.ResponseWriter, r *http.Request) {
	caller, ok := a.visionCaller(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req gradeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, visionReply{Message: "could not read the grade: " + err.Error()})
		return
	}
	id := strings.TrimSpace(firstNonEmptyStr(req.ID, req.Ref))
	grade := strings.ToLower(strings.TrimSpace(req.Grade))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, visionReply{Message: "which card? the grade needs an id"})
		return
	}
	valid := false
	for _, g := range reviewGrades {
		valid = valid || g == grade
	}
	if !valid {
		writeJSON(w, http.StatusBadRequest, visionReply{Message: fmt.Sprintf("grade must be one of %s", strings.Join(reviewGrades, ", "))})
		return
	}
	args := map[string]any{"ref": id, "grade": grade}
	if at := strings.TrimSpace(req.ReviewedAt); at != "" {
		if _, err := time.Parse(time.RFC3339, at); err != nil {
			writeJSON(w, http.StatusBadRequest, visionReply{Message: "reviewed_at must be a time with its UTC offset, like 2026-12-13T16:05:00+01:00"})
			return
		}
		args["reviewed_at"] = at
	}
	meta, ok := a.callVision(w, r, caller, capVisionReviewGrade, args)
	if !ok {
		return
	}
	dueOn, _ := meta["due_on"].(string)
	dup, _ := meta["duplicate"].(bool)
	stale, _ := meta["stale"].(bool)
	writeJSON(w, http.StatusOK, gradeReply{visionReply: visionReply{OK: true}, DueOn: dueOn, Duplicate: dup, Stale: stale})
}

// reshape copies a peer's answer into a typed value through its JSON form, so a fake that
// returns Go slices and the runtime that returns decoded JSON read the same.
func reshape(in map[string]any, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
