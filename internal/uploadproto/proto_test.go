package uploadproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"
)

// countingReader records how many bytes a decoder pulled from the stream, so a
// test can prove an oversized body was refused without being read.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestRequestRoundTrip(t *testing.T) {
	h := RequestHeader{
		Op:     OpProcess,
		Kind:   KindEPUB,
		Genres: []string{"sf", "prose_classic"},
		Edits:  json.RawMessage(`{"title":"x"}`),
		Limits: json.RawMessage(`{"max_fb2_bytes":1}`),
		Probe: &ProbeTargets{TCP: []string{"a:1"}, DNS: []string{"b"}, Files: []string{"/c"},
			Leave: true, IPC: true, Keyring: true},
	}
	var buf bytes.Buffer
	if err := WriteRequest(&buf, &h, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	got, input, err := ReadRequest(&buf, 1<<16, 16)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, h) {
		t.Fatalf("header = %+v, want %+v", got, h)
	}
	if !bytes.Equal(input, []byte{1, 2, 3}) {
		t.Fatalf("input = %v", input)
	}
	if buf.Len() != 0 {
		t.Fatalf("%d bytes left unread", buf.Len())
	}
}

func TestReadRequestRefusesOversizeHeader(t *testing.T) {
	const maxHeader = 64
	var frame bytes.Buffer
	_ = binary.Write(&frame, binary.BigEndian, uint32(maxHeader+1))
	frame.Write(bytes.Repeat([]byte{'{'}, maxHeader+1))
	cr := &countingReader{r: &frame}
	if _, _, err := ReadRequest(cr, maxHeader, 16); !errors.Is(err, ErrFrame) {
		t.Fatalf("err = %v, want ErrFrame", err)
	}
	if cr.n > 4 {
		t.Fatalf("read %d bytes, want only the 4-byte length", cr.n)
	}
}

func TestReadRequestRefusesOversizeInput(t *testing.T) {
	const maxHeader, maxInput = 1 << 10, 16
	var buf bytes.Buffer
	if err := WriteRequest(&buf, &RequestHeader{Op: OpProbe}, make([]byte, maxInput+1)); err != nil {
		t.Fatal(err)
	}
	cr := &countingReader{r: &buf}
	if _, _, err := ReadRequest(cr, maxHeader, maxInput); !errors.Is(err, ErrFrame) {
		t.Fatalf("err = %v, want ErrFrame", err)
	}
	if cr.n > maxHeader+12 {
		t.Fatalf("read %d bytes, want at most %d", cr.n, maxHeader+12)
	}
}

func TestReadRequestRefusesBadJSONAndTrailingBytes(t *testing.T) {
	var frame bytes.Buffer
	_ = binary.Write(&frame, binary.BigEndian, uint32(3))
	frame.WriteString("{x}")
	_ = binary.Write(&frame, binary.BigEndian, uint64(0))
	if _, _, err := ReadRequest(&frame, 64, 16); !errors.Is(err, ErrFrame) {
		t.Fatalf("bad json: err = %v, want ErrFrame", err)
	}

	var buf bytes.Buffer
	_ = WriteRequest(&buf, &RequestHeader{Op: OpProbe}, nil)
	buf.WriteByte(0)
	if _, _, err := ReadRequest(&buf, 64, 16); !errors.Is(err, ErrFrame) {
		t.Fatalf("trailing byte: err = %v, want ErrFrame", err)
	}
}

func reply(t *testing.T, sections ...any) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	for i := 0; i < len(sections); i += 2 {
		if err := WriteSection(&buf, sections[i].(byte), sections[i+1].([]byte)); err != nil {
			t.Fatal(err)
		}
	}
	return &buf
}

func TestReadReplyRoundTrip(t *testing.T) {
	buf := reply(t, SectionFB2, []byte("fb2"), SectionMeta, []byte("{}"), SectionEnd, []byte{})
	got, err := ReadReply(buf, ReplyCaps{SectionFB2: 3, SectionMeta: 2})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Sections[SectionFB2]) != "fb2" || string(got.Sections[SectionMeta]) != "{}" {
		t.Fatalf("sections = %v", got.Sections)
	}
	if _, ok := got.Sections[SectionEnd]; ok {
		t.Fatal("end marker must not be returned as a section")
	}
}

func TestReadReplyCaps(t *testing.T) {
	const capF = 8
	buf := reply(t, SectionFB2, make([]byte, capF+1), SectionEnd, []byte{})
	cr := &countingReader{r: buf}
	if _, err := ReadReply(cr, ReplyCaps{SectionFB2: capF}); !errors.Is(err, ErrSectionTooLarge) {
		t.Fatalf("err = %v, want ErrSectionTooLarge", err)
	}
	if cr.n > 9 {
		t.Fatalf("read %d bytes, want only the 9-byte section head", cr.n)
	}
}

func TestReadReplyRejects(t *testing.T) {
	caps := ReplyCaps{SectionFB2: 8, SectionMeta: 8}
	cases := []struct {
		name string
		buf  *bytes.Buffer
		want error
	}{
		{"unknown tag", reply(t, byte('Q'), []byte("x"), SectionEnd, []byte{}), ErrUnknownSection},
		{"tag without cap", reply(t, SectionMOBI, []byte("x"), SectionEnd, []byte{}), ErrUnknownSection},
		{"duplicate", reply(t, SectionFB2, []byte("a"), SectionFB2, []byte("b"), SectionEnd, []byte{}), ErrDuplicateSection},
		{"no end", reply(t, SectionFB2, []byte("a")), ErrNoEnd},
		{"end with body", reply(t, SectionEnd, []byte("x")), ErrFrame},
		{"cut length", bytes.NewBuffer([]byte{SectionFB2, 0, 0, 0}), ErrFrame},
		{"cut body", bytes.NewBuffer(append([]byte{SectionFB2, 0, 0, 0, 0, 0, 0, 0, 5}, 'a')), ErrFrame},
		{"bytes after end", func() *bytes.Buffer { b := reply(t, SectionEnd, []byte{}); b.WriteByte(1); return b }(), ErrFrame},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReadReply(tc.buf, caps); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// A header is exactly one JSON value: a stray closing delimiter after it is
// malformed, not ignorable (review S3).
func TestReadRequestRefusesTrailingHeaderData(t *testing.T) {
	for _, header := range []string{`{"op":"probe"}}`, `{"op":"probe"}]`, `{"op":"probe"}{}`, `{"op":"probe"} x`} {
		var frame bytes.Buffer
		_ = binary.Write(&frame, binary.BigEndian, uint32(len(header)))
		frame.WriteString(header)
		_ = binary.Write(&frame, binary.BigEndian, uint64(0))
		if h, _, err := ReadRequest(&frame, 1024, 1024); !errors.Is(err, ErrFrame) {
			t.Errorf("header %q: op %q, err %v, want ErrFrame", header, h.Op, err)
		}
	}
	var ok bytes.Buffer
	header := "{\"op\":\"probe\"} \n"
	_ = binary.Write(&ok, binary.BigEndian, uint32(len(header)))
	ok.WriteString(header)
	_ = binary.Write(&ok, binary.BigEndian, uint64(0))
	if _, _, err := ReadRequest(&ok, 1024, 1024); err != nil {
		t.Fatalf("trailing whitespace refused: %v", err)
	}
}
