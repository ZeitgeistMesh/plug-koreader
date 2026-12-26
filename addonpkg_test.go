package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTheAddonPackageNeedsAPairedDevice(t *testing.T) {
	a := testApp()
	rec := httptest.NewRecorder()
	a.serveAddonPackage(rec, httptest.NewRequest(http.MethodGet, "/api/addon", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d for an unpaired caller", rec.Code)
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
