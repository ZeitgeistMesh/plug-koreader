package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The two routes the morning work added to the device paths: each answers a paired e-reader, and
// gives NOTHING to a call without a token, with a made-up one, with a revoked one, or for a revoked
// device. The edge passes these paths straight to the plug, so this is the only check there is.
func TestTheNewDeviceRoutesGiveNothingWithoutALiveToken(t *testing.T) {
	routes := map[string]func(a *app) http.HandlerFunc{
		"/api/morning": func(a *app) http.HandlerFunc { return a.serveMorningPacket },
		"/api/addon":   func(a *app) http.HandlerFunc { return a.serveAddonPackage },
	}
	for path, handler := range routes {
		a := morningApp(t, morningFixture(), on(nil))
		dev, token, tk := pairedDevice(t, a)
		call := func(method, bearer string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(method, path, nil)
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			r.Header.Set("Remote-Email", "reader@zm.is") // a forged identity counts for nothing
			handler(a)(w, r)
			return w
		}
		refused := func(what string, w *httptest.ResponseRecorder) {
			t.Helper()
			body := w.Body.String()
			if w.Code != http.StatusUnauthorized || strings.Contains(body, `"files"`) || strings.Contains(body, `"days"`) || strings.Contains(body, `"ok":true`) {
				t.Errorf("%s, %s: %d %s", path, what, w.Code, body)
			}
		}
		if w := call(http.MethodGet, token); w.Code != http.StatusOK {
			t.Fatalf("%s with a paired token: %d %s", path, w.Code, w.Body)
		}
		if w := call(http.MethodPost, token); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s by POST: %d", path, w.Code)
		}
		refused("no token", call(http.MethodGet, ""))
		refused("a made-up token", call(http.MethodGet, "kor_0000000000000000000000000000"))
		a.revokeDevice(httptest.NewRequest(http.MethodPost, "/pair", nil), tk, dev.ID)
		refused("a revoked token", call(http.MethodGet, token))
	}
}

// The package must never carry the loader, and every hash must be of the body beside it.
func TestTheAddonPackage(t *testing.T) {
	p, err := currentAddon()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range p.Files {
		names[f.Name] = true
		if sum([]byte(f.Body)) != f.SHA256 {
			t.Errorf("%s: wrong hash", f.Name)
		}
	}
	for _, want := range []string{"zmsync_core.lua", "zmsync_morning.lua", "zmsync_update.lua", "zmsync_vision.lua", "zmsync_store.lua", "ca.pem"} {
		if !names[want] {
			t.Errorf("%s is missing", want)
		}
	}
	for name := range addonFixed {
		if names[name] {
			t.Errorf("%s must not be updatable", name)
		}
	}
	raw, _ := json.Marshal(p)
	if len(p.Version) != 16 || len(raw) > 2<<20 {
		t.Errorf("version %q, %d bytes", p.Version, len(raw))
	}
}
