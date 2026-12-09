// Package uploadproto is the wire format between the upload coordinator and the
// sandboxed upload parser.
//
// A request is a uint32 big-endian header length, the JSON header, a uint64
// big-endian input length and the input bytes. A reply is a sequence of
// sections, each a tag byte, a uint64 big-endian length and the bytes, closed by
// an empty SectionEnd. Readers enforce every size before reading a body, so a
// hostile peer can never make the other side buffer more than it agreed to.
package uploadproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Operations a request can ask for.
const (
	OpProbe   = "probe"
	OpProcess = "process"
	OpSend    = "send"
)

// Upload kinds the coordinator routes by. The parser decides what the bytes
// really are; the kind only selects the reader.
const (
	KindEPUB   = "epub"
	KindFB2    = "fb2"
	KindFB2Zip = "fb2zip"
)

// Reply section tags.
const (
	SectionFB2    byte = 'F'
	SectionMeta   byte = 'M'
	SectionReport byte = 'R'
	SectionEPUB   byte = 'E'
	SectionMOBI   byte = 'K'
	SectionError  byte = 'X'
	SectionProbe  byte = 'P'
	SectionEnd    byte = 'Z'
)

var (
	ErrFrame            = errors.New("uploadproto: malformed frame")
	ErrSectionTooLarge  = errors.New("uploadproto: section over its cap")
	ErrUnknownSection   = errors.New("uploadproto: unexpected section")
	ErrDuplicateSection = errors.New("uploadproto: section repeated")
	ErrNoEnd            = errors.New("uploadproto: reply ended without its end marker")
)

// RequestHeader describes one job. Edits and Limits stay raw here: the job
// decodes them under its own bounds.
type RequestHeader struct {
	Op     string          `json:"op"`
	Kind   string          `json:"kind,omitempty"`
	Genres []string        `json:"genres,omitempty"`
	Edits  json.RawMessage `json:"edits,omitempty"`
	Limits json.RawMessage `json:"limits,omitempty"`
	Probe  *ProbeTargets   `json:"probe,omitempty"`
}

// ProbeTargets lists what a probe job tries to reach or read, and which traces
// it leaves for the next job to look for.
type ProbeTargets struct {
	TCP   []string `json:"tcp,omitempty"`
	DNS   []string `json:"dns,omitempty"`
	Files []string `json:"files,omitempty"`
	// Leave makes the job leave a marker file and a process in its own session.
	Leave bool `json:"leave,omitempty"`
	// IPC makes the job look for and leave a SysV shared memory segment and a
	// POSIX message queue. Only meaningful in the parser's own IPC namespace.
	IPC bool `json:"ipc,omitempty"`
	// Keyring makes the job try the per-user kernel keyring.
	Keyring bool `json:"keyring,omitempty"`
}

// WriteRequest writes one request frame.
func WriteRequest(w io.Writer, h *RequestHeader, input []byte) error {
	head, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if uint64(len(head)) > uint64(^uint32(0)) {
		return fmt.Errorf("%w: header too long", ErrFrame)
	}
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], uint32(len(head))) // #nosec G115 -- bounded by the check above
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(input)))
	for _, part := range [][]byte{prefix[:], head, size[:], input} {
		if _, err := w.Write(part); err != nil {
			return err
		}
	}
	return nil
}

// ReadRequest reads exactly one request frame and refuses anything after it.
func ReadRequest(r io.Reader, maxHeader int, maxInput int64) (RequestHeader, []byte, error) {
	var h RequestHeader
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return h, nil, fmt.Errorf("%w: header length: %v", ErrFrame, err)
	}
	headLen := binary.BigEndian.Uint32(prefix[:])
	if maxHeader < 0 || uint64(headLen) > uint64(maxHeader) {
		return h, nil, fmt.Errorf("%w: header of %d bytes", ErrFrame, headLen)
	}
	head := make([]byte, headLen)
	if _, err := io.ReadFull(r, head); err != nil {
		return h, nil, fmt.Errorf("%w: header: %v", ErrFrame, err)
	}
	dec := json.NewDecoder(bytes.NewReader(head))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return RequestHeader{}, nil, fmt.Errorf("%w: header json: %v", ErrFrame, err)
	}
	// The header is exactly one JSON value. More() only looks for another
	// element inside an array or object, so ask for the next token instead:
	// anything but EOF, a stray '}' or ']' included, is malformed.
	if _, err := dec.Token(); err != io.EOF {
		return RequestHeader{}, nil, fmt.Errorf("%w: data after header json", ErrFrame)
	}
	var size [8]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return RequestHeader{}, nil, fmt.Errorf("%w: input length: %v", ErrFrame, err)
	}
	inputLen := binary.BigEndian.Uint64(size[:])
	if maxInput < 0 || inputLen > uint64(maxInput) {
		return RequestHeader{}, nil, fmt.Errorf("%w: input of %d bytes", ErrFrame, inputLen)
	}
	input := make([]byte, inputLen)
	if _, err := io.ReadFull(r, input); err != nil {
		return RequestHeader{}, nil, fmt.Errorf("%w: input: %v", ErrFrame, err)
	}
	if err := expectEOF(r); err != nil {
		return RequestHeader{}, nil, err
	}
	return h, input, nil
}

// WriteSection writes one reply section.
func WriteSection(w io.Writer, tag byte, data []byte) error {
	var head [9]byte
	head[0] = tag
	binary.BigEndian.PutUint64(head[1:], uint64(len(data)))
	if _, err := w.Write(head[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

// ReplyCaps is the largest body the reader accepts per section tag. A tag that
// is not in the map is refused; SectionEnd is always accepted and must be empty.
type ReplyCaps map[byte]int64

// Reply holds the sections of one reply, without the end marker.
type Reply struct {
	Sections map[byte][]byte
}

// ReadReply reads sections until SectionEnd and refuses anything after it.
func ReadReply(r io.Reader, caps ReplyCaps) (Reply, error) {
	out := Reply{Sections: map[byte][]byte{}}
	for {
		var head [9]byte
		n, err := io.ReadFull(r, head[:])
		if err == io.EOF && n == 0 {
			return Reply{}, ErrNoEnd
		}
		if err != nil {
			return Reply{}, fmt.Errorf("%w: section head: %v", ErrFrame, err)
		}
		tag, size := head[0], binary.BigEndian.Uint64(head[1:])
		if tag == SectionEnd {
			if size != 0 {
				return Reply{}, fmt.Errorf("%w: end marker with a body", ErrFrame)
			}
			if err := expectEOF(r); err != nil {
				return Reply{}, err
			}
			return out, nil
		}
		limit, ok := caps[tag]
		if !ok {
			return Reply{}, fmt.Errorf("%w: tag %q", ErrUnknownSection, tag)
		}
		if _, seen := out.Sections[tag]; seen {
			return Reply{}, fmt.Errorf("%w: tag %q", ErrDuplicateSection, tag)
		}
		if limit < 0 || size > uint64(limit) {
			return Reply{}, fmt.Errorf("%w: tag %q has %d bytes, cap %d", ErrSectionTooLarge, tag, size, limit)
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return Reply{}, fmt.Errorf("%w: section %q body: %v", ErrFrame, tag, err)
		}
		out.Sections[tag] = body
	}
}

func expectEOF(r io.Reader) error {
	var one [1]byte
	n, err := r.Read(one[:])
	// io.Reader allows (0, nil); retry a few times instead of spinning forever.
	for tries := 0; n == 0 && err == nil && tries < 16; tries++ {
		n, err = r.Read(one[:])
	}
	if n > 0 {
		return fmt.Errorf("%w: bytes after the frame", ErrFrame)
	}
	if err != io.EOF {
		return fmt.Errorf("%w: after the frame: %v", ErrFrame, err)
	}
	return nil
}
