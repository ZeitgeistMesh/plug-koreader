package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The copy of pdf.js we serve is the published 4.10.38, byte for byte, with its licence, and the
// reader tells it never to build code from a book.
func TestThePDFLibraryIsOurOwnPinnedCopy(t *testing.T) {
	want := map[string]string{
		"pdf.min.mjs":        "44ec6f011027ee77791386b66c14876a5fc29e20bf0433c07c6726fff7212b72",
		"pdf.worker.min.mjs": "bd88805178a26c729db8c0107a5b630cb900ec070f4d8c7529a3e45530afd41d",
		"LICENSE":            "0d542e0c8804e39aa7f37eb00da5a762149dc682d7829451287e11b938e94594",
	}
	for name, sum := range want {
		rec := httptest.NewRecorder()
		servePDFJS(rec, httptest.NewRequest(http.MethodGet, pdfJSPath+name, nil))
		got := sha256.Sum256(rec.Body.Bytes())
		if rec.Code != http.StatusOK || hex.EncodeToString(got[:]) != sum {
			t.Errorf("%s: status %d, sha256 %x", name, rec.Code, got)
		}
		if strings.HasSuffix(name, ".mjs") && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s is served as %q, which a browser will not run as a module", name, rec.Header().Get("Content-Type"))
		}
	}
	rec := httptest.NewRecorder()
	servePDFJS(rec, httptest.NewRequest(http.MethodGet, pdfJSPath+"other.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("an unknown name answers %d", rec.Code)
	}
	if !strings.Contains(readerPDFJS, "isEvalSupported:false") {
		t.Error("pdf.js may still build code from a book")
	}
}
