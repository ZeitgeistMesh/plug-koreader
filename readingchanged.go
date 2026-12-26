package main

// readingchanged.go: a sync that stored new reading says so, so Habits can tick a reading habit at once
// (plug-habits readingsoon.go) rather than at its next hourly pass.

import (
	"encoding/json"
	"strings"
)

// SubjectReadingChanged is published (best effort) after a sync stores new reading. It names whose reading changed and
// nothing else; the subscriber reads the sessions through reader.reading.sessions as that person.
const SubjectReadingChanged = "xats.koreader.reading.changed"

func (a *app) emitReadingChanged(subject, workspace string) {
	if strings.TrimSpace(subject) == "" {
		return
	}
	if a.readingSaid != nil {
		a.readingSaid(subject, workspace)
		return
	}
	if a.rt == nil || a.rt.Conn() == nil {
		return
	}
	payload, err := json.Marshal(AnnotationsChangedEvent{Subject: subject, Workspace: workspace})
	if err != nil {
		return
	}
	_ = a.rt.Conn().Publish(SubjectReadingChanged, payload)
}
