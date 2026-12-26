package main

// pdfjs.go — our own copy of pdf.js, served from this binary.
//
// pdfjs/ holds pdfjs-dist 4.10.38 (legacy build, for older browsers), unchanged, with its Apache-2.0
// licence. To update: take the same three files from the npm package, check the package against the
// registry's integrity value, then change pdfJSVersion and the hashes in pdfjs_test.go.

import (
	"embed"
	"net/http"
	"strings"
)

//go:embed pdfjs/LICENSE pdfjs/pdf.min.mjs pdfjs/pdf.worker.min.mjs
var pdfJSFS embed.FS

const (
	pdfJSVersion = "4.10.38"
	pdfJSPath    = booksPath + "/pdfjs/" + pdfJSVersion + "/"
	pdfJSURL     = pdfJSPath + "pdf.min.mjs"
	pdfWorkerURL = pdfJSPath + "pdf.worker.min.mjs"
)

// servePDFJS serves the library and its licence. They are public files, the same for everyone; the
// address carries the version, so a browser may keep them.
func servePDFJS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, pdfJSPath)
	ctype := "text/javascript; charset=utf-8"
	switch name {
	case "pdf.min.mjs", "pdf.worker.min.mjs":
	case "LICENSE":
		ctype = "text/plain; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	body, err := pdfJSFS.ReadFile("pdfjs/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(body)
}
