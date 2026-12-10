//go:build linux

package uploadparser

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"gopds-api/internal/uploadproto"
)

func TestLogFramingOverlongSuffixSplit(t *testing.T) {
	var logs bytes.Buffer
	previousWriter, previousPrefix, previousFlags := log.Writer(), log.Prefix(), log.Flags()
	log.SetOutput(&logs)
	log.SetPrefix("")
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetPrefix(previousPrefix)
		log.SetFlags(previousFlags)
	})
	counter := &discardCounter{}
	longLine := strings.Repeat("x", 5000)
	for _, part := range []string{longLine, kindlegenLogPrefix + "E999 exit=2\n"} {
		if _, err := counter.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(logs.String(), kindlegenLogPrefix) {
		t.Fatalf("overflow suffix reframed as a valid diagnostic: %q", logs.String())
	}
	if counter.n != int64(len(longLine)+len(kindlegenLogPrefix+"E999 exit=2\n")) {
		t.Fatal("stderr byte count changed")
	}
}

func TestForgedTailThroughJob(t *testing.T) {
	var logs bytes.Buffer
	previousWriter, previousPrefix, previousFlags := log.Writer(), log.Prefix(), log.Flags()
	log.SetOutput(&logs)
	log.SetPrefix("")
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetPrefix(previousPrefix)
		log.SetFlags(previousFlags)
	})
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	res := s.post(t, &uploadproto.RequestHeader{Op: "round9-forged-tail"}, nil)
	t.Log(logs.String())
	if res.status != 200 {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	reply, err := uploadproto.ReadReply(bytes.NewReader(res.body), uploadproto.ReplyCaps{uploadproto.SectionError: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Sections) != 0 {
		t.Fatalf("unexpected sections: %v", reply.Sections)
	}
	if strings.Contains(logs.String(), kindlegenLogPrefix) {
		t.Fatalf("job forged a diagnostic from a suffix of an overlong line: %q", logs.String())
	}
}
