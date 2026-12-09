//go:build linux

package uploadparser

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
)

func TestProcessMetadataLimitsAfterNormalization(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	for _, name := range []string{"contributors", "isbn_bytes", "normalized_title"} {
		t.Run(name, func(t *testing.T) {
			lim := uploadgate.DefaultLimits()
			input := opsFB2("Title", "Safe text")
			switch name {
			case "contributors":
				lim.Meta.MaxContributors = 1
				input = strings.Replace(input, "</author>", `</author><author><first-name>Other</first-name><last-name>Writer</last-name></author>`, 1)
			case "isbn_bytes":
				input = strings.Replace(
					input, "</description>",
					`<publish-info><isbn>`+strings.Repeat("я", 32)+`</isbn></publish-info></description>`, 1,
				)
			case "normalized_title":
				input = strings.Replace(input, "<book-title>Title</book-title>", "<book-title>"+strings.Repeat("\u0958", 256)+"</book-title>", 1)
			}
			raw, err := json.Marshal(lim)
			if err != nil {
				t.Fatal(err)
			}
			reply := postOps(t, s, opsRequest(uploadproto.KindFB2, raw), []byte(input))
			if x := reply.Sections[uploadproto.SectionError]; len(x) > 0 {
				t.Fatalf("process refused the book: %s", x)
			}
			var meta uploadgate.Metadata
			if err := json.Unmarshal(reply.Sections[uploadproto.SectionMeta], &meta); err != nil {
				t.Fatal(err)
			}
			if len(meta.Authors)+len(meta.Translators) > lim.Meta.MaxContributors ||
				len(meta.ISBN) > lim.Meta.MaxISBNBytes || utf8.RuneCountInString(meta.Title) > lim.Meta.MaxTitleRunes {
				t.Errorf("real child returned over-limit metadata: %+v", meta)
			}
			if !s.d.Healthy() {
				t.Error("dispatcher unhealthy")
			}
			if kids := childrenOfTest(t); len(kids) != 0 {
				t.Fatalf("surviving children: %v", kids)
			}
		})
	}
}
