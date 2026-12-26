package main

// addonpkg.go — the plugin as a paired e-reader fetches it: "Update addon" in its menu.
//
// The files are the ones compiled into this binary. main.lua (the loader that can go back to an
// older version) and _meta.lua are not in it: they are only ever copied onto the reader by hand,
// so a bad update can never damage the thing that undoes a bad update.
//
// The version is the hash of the files' names and hashes, so it changes exactly when they do and
// the reader can work out the same value for the files it is running.

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"sync"
)

type addonFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Body   string `json:"body"`
}

type addonPackage struct {
	OK      bool        `json:"ok"`
	Version string      `json:"version"`
	Files   []addonFile `json:"files"`
}

// addonFixed are the files an update never carries.
var addonFixed = map[string]bool{"main.lua": true, "_meta.lua": true}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

var currentAddon = sync.OnceValues(func() (addonPackage, error) {
	p := addonPackage{OK: true}
	entries, err := fs.ReadDir(addonFS, "addon/"+addonDirName)
	if err != nil {
		return p, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || addonFixed[name] || !(strings.HasSuffix(name, ".lua") || name == "ca.pem") {
			continue
		}
		body, err := addonFS.ReadFile("addon/" + addonDirName + "/" + name)
		if err != nil {
			return p, err
		}
		p.Files = append(p.Files, addonFile{Name: name, SHA256: sum(body), Body: string(body)})
	}
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Name < p.Files[j].Name })
	var lines strings.Builder
	for _, f := range p.Files {
		lines.WriteString(f.Name + " " + f.SHA256 + "\n")
	}
	p.Version = sum([]byte(lines.String()))[:16]
	return p, nil
})

// addonVersion is what a sync tells the reader, or nothing when it cannot be worked out.
func addonVersion() string {
	p, err := currentAddon()
	if err != nil {
		return ""
	}
	return p.Version
}

// serveAddonPackage is GET /api/addon, for a paired e-reader.
func (a *app) serveAddonPackage(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.visionCaller(w, r, http.MethodGet); !ok {
		return
	}
	p, err := currentAddon()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, visionReply{Message: "the addon could not be read"})
		return
	}
	writeJSON(w, http.StatusOK, p)
}
