package converter

// preview_links.go decides what every link of a book leads to in the online
// reader. One resolver, built once per book, answers for every part of the
// reader that reads a link: the chunker pulling notes into a portion and
// budgeting its drafts, the renderer drawing the link, and UsedBinaries
// choosing which note pictures to prepare. Each of them once looked the
// fragment up in its own set of known targets (notes only, or the notes and
// blocks of one portion), and a link drawn to a block could still pull the
// note its decoded spelling named.

import (
	"net/url"
	"strings"
)

// previewLinks is every target a link of the book can lead to: the notes
// the reader can show and the ids the blocks of the main body own.
type previewLinks struct {
	notes   map[string]*FB2BodySection // key -> note
	ordered []*FB2BodySection          // the same notes, in source order
	blocks  map[string]bool            // keys a main-body block owns
}

// previewLinkTarget is what one link leads to: a note or a block, by key.
type previewLinkTarget struct {
	key  string
	note bool
}

// newPreviewLinks indexes a book's targets. blocks are the book's flattened
// blocks; a block that owns its id is the one a link to that id reaches.
// noteKey normalises a note's id.
func newPreviewLinks(doc *FB2Document, blocks []chunkBlock, noteKey func(*FB2BodySection) string) *previewLinks {
	notes, ordered := previewNoteIndex(doc, noteKey)
	return &previewLinks{notes: notes, ordered: ordered, blocks: ownedBlockKeys(blocks)}
}

// ownedBlockKeys is the key of every block that owns its id.
func ownedBlockKeys(blocks []chunkBlock) map[string]bool {
	keys := make(map[string]bool)
	for _, block := range blocks {
		if !block.ownsID {
			continue
		}
		if key := anchorKey(blockRawID(block)); key != "" {
			keys[key] = true
		}
	}
	return keys
}

// previewNoteKey is the key a note is known by.
func previewNoteKey(note *FB2BodySection) string {
	return anchorKey(note.ID)
}

// resolveHref is the one target of a link, or false when it leads nowhere
// in the book. Only a fragment can lead anywhere. Its spelling as written is
// tried before its percent-decoded spelling, and for one spelling a note
// before a block, as in the EPUB.
func (l *previewLinks) resolveHref(href string) (previewLinkTarget, bool) {
	fragment, ok := strings.CutPrefix(strings.TrimSpace(href), "#")
	if !ok || fragment == "" {
		return previewLinkTarget{}, false
	}
	for _, key := range fragmentKeys(fragment) {
		if l.notes[key] != nil {
			return previewLinkTarget{key: key, note: true}, true
		}
		if l.blocks[key] {
			return previewLinkTarget{key: key}, true
		}
	}
	return previewLinkTarget{}, false
}

// linkTargets is the resolver the portion's links are drawn with: the
// book's, set by ChunkPreview. A portion assembled by hand, without its
// book, resolves against what it holds.
func (c *PreviewChunk) linkTargets() *previewLinks {
	if c.links != nil {
		return c.links
	}
	notes := make(map[string]*FB2BodySection)
	var ordered []*FB2BodySection
	for _, note := range c.notes {
		if note == nil {
			continue
		}
		key := previewNoteKey(note)
		if key == "" || notes[key] != nil {
			continue
		}
		notes[key] = note
		ordered = append(ordered, note)
	}
	return &previewLinks{notes: notes, ordered: ordered, blocks: ownedBlockKeys(c.blocks)}
}

// previewNoteIndex is every footnote the reader can show, by its key, and
// the same notes in source order. A note is any section of the notes bodies
// that carries an id, at any depth: notes are often grouped under a section
// such as «Примечания» that carries none, and indexing the top level only
// lost every grouped note. The bodies are walked in order, each section
// before its subsections, and the first section with a key is its note, so
// a reference has one target. key normalises a note's id; "" is no note.
func previewNoteIndex(doc *FB2Document, key func(*FB2BodySection) string) (map[string]*FB2BodySection, []*FB2BodySection) {
	byKey := make(map[string]*FB2BodySection)
	var ordered []*FB2BodySection
	if doc == nil {
		return byKey, nil
	}
	WalkSections(doc.Notes, 1, func(note *FB2BodySection, _ int) {
		k := key(note)
		if k == "" {
			return
		}
		if _, taken := byKey[k]; taken {
			return
		}
		byKey[k] = note
		ordered = append(ordered, note)
	})
	return byKey, ordered
}

// fragmentKeys is every key a fragment may name, in the order they are
// tried: the fragment as written, then percent-decoded, the usual spelling
// of a non-ASCII id. Empty and repeated keys are left out.
func fragmentKeys(fragment string) []string {
	var keys []string
	if key := anchorKey(fragment); key != "" {
		keys = append(keys, key)
	}
	if decoded, err := url.PathUnescape(fragment); err == nil && decoded != fragment {
		if key := anchorKey(decoded); key != "" && (len(keys) == 0 || keys[0] != key) {
			keys = append(keys, key)
		}
	}
	return keys
}
