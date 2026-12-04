package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"xf/controller/pkg/webui"
)

// Owner ef07a351 (26 Nov), on the reading calendar: "this should be still coloured - the grey theme
// removed the colours". The house accent became graphite on 24 Nov, and the reading calendar's data
// colours were the accent: the year grid's five bands, and the first book's tone on the month view,
// went grey with it. A DATA colour is not the house accent; it is a hue that says "more" or "this book".
//
// These resolve every token the calendar's data colours use against the real palette in BOTH themes
// (the shared dark root and ThemeLightVars) and require a hue, not a grey: the spread of the colour's
// channels. A graphite (#b7c0cc, #3d4652) spreads under 30; the hues here spread over 60.

func hexChroma(t *testing.T, hex string) int {
	t.Helper()
	h := strings.TrimPrefix(hex, "#")
	if len(h) != 6 {
		t.Fatalf("not a 6-digit colour: %q", hex)
	}
	lo, hi := 255, 0
	for i := 0; i < 6; i += 2 {
		v, err := strconv.ParseInt(h[i:i+2], 16, 32)
		if err != nil {
			t.Fatalf("colour %q: %v", hex, err)
		}
		lo, hi = min(lo, int(v)), max(hi, int(v))
	}
	return hi - lo
}

// tokenColour resolves a custom property to its literal in one theme: the page's own definition
// first (the calendar CSS), then the shared palette.
func tokenColour(t *testing.T, name string, light bool) string {
	t.Helper()
	root := `:root\{[^}]*--` + regexp.QuoteMeta(name) + `:(#[0-9a-fA-F]{6})`
	src := webui.BaseCSS + koCalCSS()
	if light {
		root = `:root\[data-theme="light"\]\{[^}]*--` + regexp.QuoteMeta(name) + `:(#[0-9a-fA-F]{6})`
		src = webui.ThemeLightVars + koCalCSS()
	}
	m := regexp.MustCompile(root).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("--%s has no literal colour in the %s theme", name, map[bool]string{false: "dark", true: "light"}[light])
	}
	return m[1]
}

// The year grid's five bands: every non-empty band is the done hue, in both themes, never the accent.
func TestTheYearGridBandsAreAHueNotTheAccent(t *testing.T) {
	for _, band := range []string{"l1", "l2", "l3", "l4"} {
		rule := regexp.MustCompile(`\.ko-` + band + `\{[^}]*\}`).FindString(koReadingCSS)
		if rule == "" {
			t.Fatalf("no .ko-%s rule", band)
		}
		if strings.Contains(rule, "var(--accent") || !strings.Contains(rule, "var(--done)") {
			t.Errorf(".ko-%s fills with the house accent, which is graphite: %s", band, rule)
		}
	}
	for _, light := range []bool{false, true} {
		if c := hexChroma(t, tokenColour(t, "done", light)); c < 60 {
			t.Errorf("--done is a grey in the theme light=%v (channel spread %d)", light, c)
		}
	}
}

// The month view's five book tones: each resolves to a hue in both themes, and no two share one.
func TestEveryBookToneIsAHueAndTheyDiffer(t *testing.T) {
	css := koCalCSS()
	for _, light := range []bool{false, true} {
		seen := map[string]string{}
		for i := 0; i <= 4; i++ {
			cls := "ko-t" + strconv.Itoa(i)
			rule := regexp.MustCompile(`\.` + cls + `\{--bar:var\(--([a-z0-9-]+)\)`).FindStringSubmatch(css)
			if rule == nil {
				t.Fatalf("no --bar token on .%s", cls)
			}
			if rule[1] == "accent" || rule[1] == "accent-fill" || rule[1] == "info" {
				t.Errorf(".%s is the house accent family (--%s), which is graphite", cls, rule[1])
				continue
			}
			colour := tokenColour(t, rule[1], light)
			if c := hexChroma(t, colour); c < 60 {
				t.Errorf(".%s (--%s %s, light=%v) is a grey: channel spread %d", cls, rule[1], colour, light, c)
			}
			if other, dup := seen[colour]; dup {
				t.Errorf(".%s and %s share the colour %s (light=%v)", cls, other, colour, light)
			}
			seen[colour] = cls
		}
	}
}

// The calendar's colours are the shared palette's tokens, never a literal: dynlint holds hardcoded_hex_colour at zero for this plug
// (the rail refused 851d611 for two, a plug-local blue). The first book's blue is the palette's data blue, --mark-2.
func TestTheCalendarHasNoHexLiteral(t *testing.T) {
	hex := regexp.MustCompile(`#[0-9a-fA-F]{6}\b`)
	for name, css := range map[string]string{"koCalCSS": koCalCSS(), "koReadingCSS": koReadingCSS} {
		if m := hex.FindAllString(css, -1); len(m) > 0 {
			t.Errorf("%s has hex literals %v: use a palette token (var(--…))", name, m)
		}
	}
	if !strings.Contains(koCalCSS(), ".ko-t0{--bar:var(--mark-2)") {
		t.Error("the first book's tone is not the palette's data blue (--mark-2)")
	}
}
