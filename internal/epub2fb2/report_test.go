package epub2fb2

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReportBuilderJSON(t *testing.T) {
	empty, err := json.Marshal((&reportBuilder{}).report())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"dropped":[]`, `"warnings":[]`, `"missing_sample":[]`} {
		if !strings.Contains(string(empty), want) {
			t.Errorf("empty report %s lacks %s", empty, want)
		}
	}

	rb := &reportBuilder{}
	rb.drop(DropContentsPage, "OEBPS/toc.xhtml", 42, "contents page")
	rb.warn(WarnFrontMatter, "OEBPS/imprint.xhtml", "sec-1", "imprint")
	r := rb.report()
	wantDrop := Dropped{Kind: DropContentsPage, Path: "OEBPS/toc.xhtml", Words: 42, Reason: "contents page"}
	if len(r.Dropped) != 1 || r.Dropped[0] != wantDrop {
		t.Errorf("dropped = %+v", r.Dropped)
	}
	wantWarn := Warning{Code: WarnFrontMatter, Path: "OEBPS/imprint.xhtml", SectionID: "sec-1", Detail: "imprint"}
	if len(r.Warnings) != 1 || r.Warnings[0] != wantWarn {
		t.Errorf("warnings = %+v", r.Warnings)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind":"contents_page"`, `"section_id":"sec-1"`, `"source_words":0`, `"missing_words":0`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("report %s lacks %s", data, want)
		}
	}
}
