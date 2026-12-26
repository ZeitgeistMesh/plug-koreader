package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func pairFrom(a *app, addr, code string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/pair", strings.NewReader(`{"code":"`+code+`"}`))
	r.Header.Set("X-Forwarded-For", addr)
	w := httptest.NewRecorder()
	a.serveAPIPair(w, r)
	return w
}

// A person who mistypes twice still pairs; an address that keeps guessing is stopped, and so are many
// addresses guessing together.
func TestPairingLimitsGuessing(t *testing.T) {
	a := testApp()
	mint := func() string {
		pc, err := newPairCode(tenant(who))
		if err != nil {
			t.Fatal(err)
		}
		if err := a.pairCodes.Put(t.Context(), pairCodeTenant(), pc.ID, &pc); err != nil {
			t.Fatal(err)
		}
		return pc.ID
	}
	code := mint()
	for _, typo := range []string{"AAAAAA", "CCCCCC"} {
		if w := pairFrom(a, "203.0.113.1", typo); w.Code != http.StatusUnauthorized {
			t.Fatalf("a typo answers %d", w.Code)
		}
	}
	if w := pairFrom(a, "203.0.113.1", code); w.Code != http.StatusOK {
		t.Fatalf("pairing after two typos: %d %s", w.Code, w.Body)
	}

	stopped := 0
	for i := 0; i < 20; i++ {
		if pairFrom(a, "203.0.113.2", "AAAAAA").Code == http.StatusTooManyRequests {
			stopped++
		}
	}
	if stopped != 20-pairPerAddrMinute {
		t.Errorf("one address: %d of 20 stopped", stopped)
	}
	// The right code is refused too while the address is over its limit.
	if w := pairFrom(a, "203.0.113.2", mint()); w.Code != http.StatusTooManyRequests {
		t.Errorf("a guessing address still pairs: %d", w.Code)
	}

	through := 0
	for i := 0; i < 300; i++ {
		if pairFrom(a, fmt.Sprintf("198.51.100.%d", i%250), "AAAAAA").Code == http.StatusUnauthorized {
			through++
		}
	}
	if through > pairAllMinute {
		t.Errorf("many addresses: %d tries got through, the shared limit is %d a minute", through, pairAllMinute)
	}
}
