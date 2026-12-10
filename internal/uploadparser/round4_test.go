//go:build linux

package uploadparser

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopds-api/internal/uploadproto"
)

func TestProbeClientGenresProcess(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	path := filepath.Join(t.TempDir(), "book.fb2")
	if err := os.WriteFile(path, []byte(opsFB2("Title", "Safe text")), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	code := runProbeClient([]string{
		"--target", s.url, "--op", uploadproto.OpProcess, "--kind", uploadproto.KindFB2,
		"--file", path, "--genres", "prose_classic,unrecognised", //nolint:misspell // XSD spelling
	}, &stdout)
	if code != 0 {
		t.Fatalf("probe-client exit %d: %s", code, stdout.String())
	}
	var result probeClientResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Sections["F"]) == 0 || len(result.Sections["E"]) == 0 || len(result.Sections["X"]) != 0 {
		t.Fatalf("unexpected sections: %s", stdout.String())
	}
}

func TestProbeClientGenresForProcessAndSend(t *testing.T) {
	for _, op := range []string{uploadproto.OpProcess, uploadproto.OpSend} {
		t.Run(op, func(t *testing.T) {
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h, _, err := uploadproto.ReadRequest(r.Body, 1<<20, 1<<20)
				if err != nil {
					t.Error(err)
					return
				}
				got = h.Genres
				_ = uploadproto.WriteSection(w, uploadproto.SectionEnd, nil)
			}))
			defer srv.Close()
			var stdout bytes.Buffer
			if code := runProbeClient([]string{"--target", srv.URL, "--op", op, "--genres", "sf,prose_classic"}, &stdout); code != 0 {
				t.Fatalf("probe-client exit %d: %s", code, stdout.String())
			}
			if strings.Join(got, ",") != "sf,prose_classic" {
				t.Fatalf("Genres = %v", got)
			}
		})
	}
}

func TestProcessErrorClasses(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	for _, tc := range []struct {
		name   string
		genres []string
		lang   string
		want   string
	}{
		{name: "no allowed genre", genres: nil, lang: "en", want: "genre_missing"},
		{name: "other metadata failure", genres: []string{"prose_classic"}, lang: "xx", want: "no_language"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := opsRequest(uploadproto.KindFB2, opsLimits(t))
			h.Genres = tc.genres
			input := strings.Replace(opsFB2("Title", "Safe text"), "<lang>en</lang>", "<lang>"+tc.lang+"</lang>", 1)
			reply := postOps(t, s, h, []byte(input))
			var x struct {
				Class string `json:"class"`
			}
			if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
				t.Fatal(err)
			}
			if x.Class != tc.want {
				t.Fatalf("class = %q, want %q", x.Class, tc.want)
			}
			if len(reply.Sections[uploadproto.SectionFB2]) != 0 || len(reply.Sections[uploadproto.SectionEPUB]) != 0 {
				t.Fatal("failed job produced artifacts")
			}
		})
	}
}
