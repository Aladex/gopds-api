//go:build linux

package uploadparser

import (
	"encoding/json"
	"testing"

	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
)

func TestProcessDocumentIDLimit(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	lim := uploadgate.DefaultLimits()
	lim.Meta.MaxIDBytes = 8
	raw, err := json.Marshal(lim)
	if err != nil {
		t.Fatal(err)
	}
	reply := postOps(t, s, opsRequest(uploadproto.KindFB2, raw), []byte(opsFB2("Title", "Safe text")))
	var x struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
		t.Fatal(err)
	}
	if x.Class != "too_large" {
		t.Fatalf("error class = %q, want too_large", x.Class)
	}
	if len(reply.Sections[uploadproto.SectionFB2]) != 0 || len(reply.Sections[uploadproto.SectionEPUB]) != 0 {
		t.Fatal("over-limit document ID produced FB2 or EPUB artifacts")
	}
	if !s.d.Healthy() {
		t.Fatal("dispatcher unhealthy")
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("surviving children: %v", kids)
	}
}
