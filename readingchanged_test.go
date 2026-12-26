package main

import (
	"net/http"
	"testing"
)

func TestASyncWithNewReadingSaysWhoseAndOnlyThen(t *testing.T) {
	a := testApp()
	_, token, tk := pairedDevice(t, a)
	var said []string
	a.readingSaid = func(subject, _ string) { said = append(said, subject) }
	send := func(token string, events ...ReadEvent) int {
		rec, _ := ingest(t, a, token, ingestRequest{Events: events})
		return rec.Code
	}
	read := ReadEvent{ID: "r1", Kind: KindRead, BookMD5: "edge", StartTime: 1700000000}
	if code := send("kor_not_a_device_token_at_all", read); code != http.StatusUnauthorized || len(said) != 0 {
		t.Fatalf("an unpaired request started something: %d %v", code, said)
	}
	send(token, ReadEvent{ID: "h1", Kind: KindHighlight, BookMD5: "edge", StartTime: 1700000100, Text: "a line"})
	if len(said) != 0 {
		t.Fatalf("a highlight is not reading: %v", said)
	}
	send(token, read)
	if len(said) != 1 || said[0] != tk.Subject {
		t.Fatalf("new reading: %v", said)
	}
	send(token, read)
	if len(said) != 1 {
		t.Fatalf("the same rows again are not news: %v", said)
	}
}
