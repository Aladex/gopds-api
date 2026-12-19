package epub2fb2

// notes.go finds the footnotes and endnotes the text links to and builds
// the FB2 notes body from them.

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// epub:type values (and ARIA roles without their doc- prefix).
const (
	typeNoteRef  = "noteref"
	typeBacklink = "backlink"
)

// noteTargetTypes mark an element as a note.
var noteTargetTypes = []string{"footnote", "endnote", "rearnote", "note"}

// notesContainerTypes mark an element as holding a book's notes.
var notesContainerTypes = []string{typeFootnotes, typeEndnotes, typeRearnotes}

// The epub:type and landmark values of notes; the English ones double as
// notes headings.
const (
	typeNotes     = "notes"
	typeFootnotes = "footnotes"
	typeEndnotes  = "endnotes"
	typeRearnotes = "rearnotes"
)

// backlinkTexts are the texts of a link from a note back to the text,
// compared lower-cased, without brackets and spaces.
var backlinkTexts = map[string]bool{
	"↑": true, "↩": true, "^": true, "назад": true, "обратно": true, "back": true, "к тексту": true,
}

// maxLabelRunes bounds the label of a link guessed to be a note
// reference: a number or a few asterisks.
const maxLabelRunes = 4

// labelTrim is what is trimmed off a reference's text to get its label.
const labelTrim = "[](){}  "

// Reasons a backlink is dropped and a notes document's text is reported.
const (
	reasonBacklinkType = "epub:type backlink"
	reasonBacklinkRef  = "link back to the reference"
	reasonBacklinkText = "backlink text"
	reasonUnreferenced = "text outside any referenced note"
	// reasonImageOutsideNotes is why an image of a notes document that no
	// note holds is dropped.
	reasonImageOutsideNotes = "image outside any referenced note"
)

// note is one note: its extent in the document at path, and the label of
// its first reference. inline marks a note read from an inline anchor up
// to the next target or heading; guesses are its references that were
// guesses, each reported.
type note struct {
	id, label, path string
	nodes           []*html.Node
	inline          bool
	guesses         []noteRef
}

// noteRef is a link found to point at a note, in the document at from;
// guessed marks a bare superscript label taken as a reference.
type noteRef struct {
	key, label, from string
	guessed          bool
}

// unresolvedRef is a link that looks like a note reference but has no
// target.
type unresolvedRef struct {
	path, href string
}

// ambiguousRef is an untyped superscript link whose target is outside any
// notes context: it stays a plain link and is reported.
type ambiguousRef struct {
	path, target string
}

// notesLandmarks are the landmark and guide types that mark a notes
// document.
var notesLandmarks = []string{typeNotes, typeEndnotes, typeFootnotes, typeRearnotes}

// notesHeadings are headings that open a book's notes, lower-cased. A
// heading is one when it is one of them or starts with one and a space
// («Примечания переводчика»).
var notesHeadings = []string{"примечания", "комментарии", "сноски", typeNotes, typeEndnotes, typeFootnotes}

// isNotesHeading reports whether a heading's text names a notes section.
func isNotesHeading(text string) bool {
	text = strings.ToLower(strings.Trim(collapse(text), " .:;"))
	for _, h := range notesHeadings {
		if text == h || strings.HasPrefix(text, h+" ") {
			return true
		}
	}
	return false
}

// noteIndex knows every note the book's links point at. It resolves note
// links for the document reader and builds the notes body.
type noteIndex struct {
	roots      map[string]*html.Node
	order      []string
	notes      []*note
	byKey      map[string]*note
	bodies     map[*html.Node]bool
	notesDocs  map[string]bool
	refAnchors map[string]bool
	unresolved []unresolvedRef
	ambiguous  []ambiguousRef
	// notesPlaces are the documents that count as notes for an untyped
	// superscript link; underNotes holds, per document, the elements that
	// follow a notes heading.
	notesPlaces map[string]bool
	underNotes  map[string]map[*html.Node]bool
	// entry names the archive entry a reference reaches: targets, the
	// documents' paths and the note keys all name entries.
	entry entryFunc
}

// collectNotes finds the notes. A link points at a note when it is marked
// as a note reference, when its target is marked as a note or sits in an
// aside, or when its target is in a notes document. A short label in
// superscript (a number or asterisks) whose target does not link back to
// it points at a note only in a notes context: a notes document, one a
// notes landmark names, one outside the linear reading order, one whose
// first heading is a notes heading, or a place under such a heading.
// Elsewhere it stays a link and is reported. Note ids follow the order of
// first reference, documents in spine order.
//
// docs, the spine and the landmarks name archive entries; entry resolves
// the references found in the documents the same way.
func collectNotes(docs map[string]*html.Node, spine []spineItem, landmarks map[string][]string, entry entryFunc) *noteIndex {
	ix := &noteIndex{
		entry: entry,
		roots: docs, byKey: map[string]*note{}, bodies: map[*html.Node]bool{},
		notesDocs: map[string]bool{}, refAnchors: map[string]bool{},
		notesPlaces: map[string]bool{}, underNotes: map[string]map[*html.Node]bool{},
	}
	ix.order = docOrder(docs, spine)
	ids := map[string]*html.Node{}
	typed := map[string]bool{}
	for _, p := range ix.order {
		indexIDs(p, docs[p], ids)
		typed[p] = isNotesTyped(docs[p])
		ix.notesPlaces[p] = typed[p]
	}
	ix.markNotesPlaces(spine, landmarks)
	refs := ix.findRefs(ids, typed)
	ix.extents(refs, ids)
	for _, r := range refs {
		n := ix.byKey[r.key]
		if r.guessed {
			n.guesses = append(n.guesses, r)
		}
		if n.id != "" {
			continue
		}
		ix.notes = append(ix.notes, n)
		n.id = fmt.Sprintf("note-%d", len(ix.notes))
		n.label = r.label
		if n.label == "" {
			n.label = strconv.Itoa(len(ix.notes))
		}
		if typed[n.path] || ix.onlyNotesAndHeadings(n.path) {
			ix.notesDocs[n.path] = true
		}
	}
	return ix
}

// onlyNotesAndHeadings reports whether every word and image of a document
// is in a note or a heading: then it is a notes document, its heading the
// notes body's title.
func (ix *noteIndex) onlyNotesAndHeadings(path string) bool {
	outside := false
	walkVisible(ix.roots[path], func(n *html.Node) bool {
		if outside || ix.bodies[n] || headingLevel(n) > 0 {
			return false
		}
		if isImageElement(n) {
			outside = true
			return false
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode && countWords(c.Data) > 0 {
				outside = true
			}
		}
		return !outside
	})
	return !outside
}

// markNotesPlaces marks the notes contexts besides typed documents: the
// documents the landmarks name as notes, those outside the linear reading
// order, those whose first heading is a notes heading and the places under
// a notes heading.
func (ix *noteIndex) markNotesPlaces(spine []spineItem, landmarks map[string][]string) {
	// A typed or landmarked notes document starts a carry whatever its
	// own heading says.
	starts := map[string]bool{}
	for p, typed := range ix.notesPlaces {
		starts[p] = typed
	}
	for _, kind := range notesLandmarks {
		for _, p := range landmarks[kind] {
			ix.notesPlaces[p] = true
			starts[p] = true
		}
	}
	for _, it := range spine {
		if !it.Linear {
			ix.notesPlaces[it.Path] = true
		}
	}
	carry := false
	for _, p := range ix.order {
		ix.underNotes[p] = underNotesHeading(ix.roots[p])
		h := firstHeadingNode(ix.roots[p])
		heading := h != nil && isNotesHeading(visibleText(h))
		if heading || h == nil && carry {
			ix.notesPlaces[p] = true
		}
		// A notes document's context runs on through the documents
		// without a heading right after it: some converters put each note
		// in a document of its own, and only the first has the heading.
		// The first document with a heading stops it.
		carry = starts[p] || heading || ix.notesPlaces[p] && h == nil
	}
}

// docOrder lists the documents in spine order, then the rest by path.
func docOrder(docs map[string]*html.Node, spine []spineItem) []string {
	order := make([]string, 0, len(docs))
	seen := map[string]bool{}
	for _, it := range spine {
		if _, ok := docs[it.Path]; ok && !seen[it.Path] {
			order = append(order, it.Path)
			seen[it.Path] = true
		}
	}
	var rest []string
	for p := range docs {
		if !seen[p] {
			rest = append(rest, p)
		}
	}
	sort.Strings(rest)
	return append(order, rest...)
}

// indexIDs maps path#id, and path#name of an a element, to the element;
// the first element with an id wins.
func indexIDs(path string, root *html.Node, ids map[string]*html.Node) {
	walkVisible(root, func(n *html.Node) bool {
		for _, key := range []string{attrID, attrName} {
			if key == attrName && n.Data != elA {
				continue
			}
			if v := strings.TrimSpace(attr(n, key)); v != "" {
				if _, dup := ids[path+"#"+v]; !dup {
					ids[path+"#"+v] = n
				}
			}
		}
		return true
	})
}

// isNotesTyped reports whether a document is a notes document: its body is
// marked as notes, or all its text is in elements marked as notes and in
// headings.
func isNotesTyped(root *html.Node) bool {
	body := findBody(root)
	if body == nil {
		return false
	}
	if hasType(body, notesContainerTypes...) {
		return true
	}
	marked, outside := false, false
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil && !outside; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode && countWords(c.Data) > 0:
				outside = true
			case c.Type != html.ElementNode || skipElements[c.Data] || headingLevel(c) > 0:
			case hasType(c, notesContainerTypes...):
				marked = true
			default:
				walk(c)
			}
		}
	}
	walk(body)
	return marked && !outside
}

// findRefs walks the documents for links that point at notes, in order.
func (ix *noteIndex) findRefs(ids map[string]*html.Node, typed map[string]bool) []noteRef {
	var refs []noteRef
	for _, path := range ix.order {
		walkVisible(ix.roots[path], func(a *html.Node) bool {
			if a.Data != elA {
				return true
			}
			if r, ok := ix.classify(path, a, ids, typed); ok {
				refs = append(refs, r)
				ix.addRefAnchors(path, a)
			}
			return true
		})
	}
	return refs
}

// refCues are what a link tells of whether it points at a note: it is
// marked as a note reference, it is a short label in superscript, its
// target document is a notes document.
type refCues struct {
	marked, guessed, typedDoc bool
}

// sure reports whether a link points at the note at t without a guess:
// it is marked, its target document is a notes document, or the target is
// marked as a note or sits in an aside.
func (c refCues) sure(t *html.Node) bool {
	return c.marked || c.typedDoc || inNoteElement(t)
}

// classify decides whether a link points at a note; a link that looks
// like a note reference but has no target is kept for the report.
func (ix *noteIndex) classify(path string, a *html.Node, ids map[string]*html.Node, typed map[string]bool) (noteRef, bool) {
	href := strings.TrimSpace(attr(a, "href"))
	target, frag, external, err := resolveEntry(path, href, ix.entry)
	if href == "" || external || err != nil || frag == "" {
		return noteRef{}, false
	}
	key := target + "#" + frag
	label := strings.Trim(collapse(visibleText(a)), labelTrim)
	cues := refCues{
		marked:   hasType(a, typeNoteRef),
		guessed:  (inSup(a) || bracketed(visibleText(a))) && label != "" && utf8.RuneCountInString(label) <= maxLabelRunes,
		typedDoc: typed[target],
	}
	t := ids[key]
	if t == nil || !canBeNote(t) {
		if cues.marked || (t == nil && (cues.guessed || cues.typedDoc)) {
			ix.unresolved = append(ix.unresolved, unresolvedRef{path: path, href: href})
		}
		return noteRef{}, false
	}
	if !ix.pointsAtNote(a, t, path, key, target, cues) {
		return noteRef{}, false
	}
	return noteRef{key: key, label: label, from: path, guessed: !cues.sure(t)}, true
}

// pointsAtNote reports whether a link from the document at from points at
// a note at t (key, in the document at target): a marked link, a target
// marked as a note or in an aside, a target in a notes document, or a
// guessed label whose target sits in a notes context. Of a pair that link
// to each other, the end in the notes context is the note; with both ends
// in one, the link is a note's way back. A guessed label whose target is
// outside one is kept for the report, unless it links back or leads out
// of a notes context, the way back from a note.
func (ix *noteIndex) pointsAtNote(a, t *html.Node, from, key, target string, cues refCues) bool {
	switch {
	case cues.sure(t):
		return true
	case !cues.guessed:
		return false
	case !ix.notesPlaces[target] && !ix.underNotes[target][t]:
		// A link from a notes context out of it leads back.
		if !ix.notesPlaces[from] && !ix.underNotes[from][a] && !linksBack(t, target, from, ix.entry) {
			ix.ambiguous = append(ix.ambiguous, ambiguousRef{path: from, target: key})
		}
		return false
	}
	return !ix.notesPlaces[from] && !ix.underNotes[from][a] || !linksBack(t, target, from, ix.entry)
}

// bracketed reports whether a link's text is wrapped in square or curly
// brackets, the way a note label is written without superscript: [1].
func bracketed(text string) bool {
	text = strings.TrimSpace(text)
	return len(text) >= 2 && (text[0] == '[' && text[len(text)-1] == ']' || text[0] == '{' && text[len(text)-1] == '}')
}

// firstHeadingNode returns a document's first visible heading.
func firstHeadingNode(root *html.Node) *html.Node {
	var h *html.Node
	walkVisible(root, func(n *html.Node) bool {
		if h == nil && headingLevel(n) > 0 {
			h = n
		}
		return h == nil
	})
	return h
}

// underNotesHeading marks the elements of a document that lie in a notes
// section: after a notes heading, through its subordinate headings, up to
// the next heading of the same or a higher level.
func underNotesHeading(root *html.Node) map[*html.Node]bool {
	under := map[*html.Node]bool{}
	notesLevel := 0 // the open notes heading's level; 0 when none is open
	walkVisible(root, func(n *html.Node) bool {
		if level := headingLevel(n); level > 0 {
			if notesLevel == 0 || level <= notesLevel {
				notesLevel = 0
				if isNotesHeading(visibleText(n)) {
					notesLevel = level
				}
			}
			return false
		}
		if notesLevel > 0 {
			under[n] = true
		}
		return true
	})
	return under
}

// inSup reports whether a link is set in superscript, inside or around it.
func inSup(a *html.Node) bool {
	for p := a.Parent; p != nil && p.Type == html.ElementNode && !htmlBlockTags[p.Data]; p = p.Parent {
		if p.Data == elSup {
			return true
		}
	}
	found := false
	walkVisible(a, func(n *html.Node) bool {
		found = found || n.Data == elSup
		return !found
	})
	return found
}

// canBeNote rules out targets that are pages or their headings: a link to
// them goes to a place in the book, not to a note.
func canBeNote(t *html.Node) bool {
	return t.Data != elBody && t.Data != "html" && headingLevel(t) == 0 && !hasType(t, notesContainerTypes...)
}

// inNoteElement reports whether t is, or is inside, an element marked as a
// note or an aside.
func inNoteElement(t *html.Node) bool {
	for n := t; n != nil && n.Type == html.ElementNode; n = n.Parent {
		if n.Data == elAside || hasType(n, noteTargetTypes...) {
			return true
		}
	}
	return false
}

// linksBack reports whether an inline target, or the inline elements
// around it, hold a link to the document at from: then the link is a
// backlink and the target is a reference. A block target is a note.
func linksBack(t *html.Node, targetPath, from string, entry entryFunc) bool {
	if htmlBlockTags[t.Data] {
		return false
	}
	top := t
	for p := t.Parent; p != nil && p.Type == html.ElementNode && !htmlBlockTags[p.Data]; p = p.Parent {
		top = p
	}
	back := false
	check := func(n *html.Node) bool {
		if n.Data == elA {
			if p, _, ext, err := resolveEntry(targetPath, attr(n, "href"), entry); !ext && err == nil && attr(n, "href") != "" && p == from {
				back = true
			}
		}
		return !back
	}
	if check(top) {
		walkVisible(top, check)
	}
	return back
}

// addRefAnchors records the anchors a backlink may point at: the link's id
// or name and the ids of the inline elements around it.
func (ix *noteIndex) addRefAnchors(path string, a *html.Node) {
	for _, key := range []string{attrID, attrName} {
		if v := strings.TrimSpace(attr(a, key)); v != "" {
			ix.refAnchors[path+"#"+v] = true
		}
	}
	for p := a.Parent; p != nil && p.Type == html.ElementNode && !htmlBlockTags[p.Data]; p = p.Parent {
		if v := strings.TrimSpace(attr(p, attrID)); v != "" {
			ix.refAnchors[path+"#"+v] = true
		}
	}
}

// extents finds each note's extent, in document order. A block target is
// the note. An inline target's note runs from its enclosing block up to
// the next note target or heading among that block's siblings. A target
// inside another note's extent shares that note.
func (ix *noteIndex) extents(refs []noteRef, ids map[string]*html.Node) {
	keysOf := map[*html.Node][]string{}
	for _, r := range refs {
		t := ids[r.key]
		if !slices.Contains(keysOf[t], r.key) {
			keysOf[t] = append(keysOf[t], r.key)
		}
	}
	claimed := map[*html.Node]*note{}
	for _, path := range ix.order {
		walkVisible(ix.roots[path], func(t *html.Node) bool {
			keys, isTarget := keysOf[t]
			if !isTarget {
				return true
			}
			n := owner(t, claimed)
			if n == nil {
				n = &note{path: path, nodes: extentOf(t, keysOf), inline: !isBlockElement(t)}
				for _, x := range n.nodes {
					claimed[x] = n
					ix.bodies[x] = true
				}
			}
			for _, k := range keys {
				ix.byKey[k] = n
			}
			return true
		})
	}
}

// owner returns the note whose extent holds n.
func owner(n *html.Node, claimed map[*html.Node]*note) *note {
	for ; n != nil; n = n.Parent {
		if c := claimed[n]; c != nil {
			return c
		}
	}
	return nil
}

func extentOf(t *html.Node, targets map[*html.Node][]string) []*html.Node {
	if isBlockElement(t) {
		return []*html.Node{t}
	}
	start := t
	for p := t.Parent; p != nil && p.Type == html.ElementNode && p.Data != elBody; p = p.Parent {
		if htmlBlockTags[p.Data] {
			start = p
			break
		}
		start = p
	}
	nodes := []*html.Node{start}
	for s := start.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == html.ElementNode && (headingLevel(s) > 0 || holdsTarget(s, targets)) {
			break
		}
		nodes = append(nodes, s)
	}
	return nodes
}

func isBlockElement(n *html.Node) bool {
	return n.Type == html.ElementNode && htmlBlockTags[n.Data]
}

// extentBlocks counts the blocks of an extent: its elements and its
// runs of text.
func extentBlocks(nodes []*html.Node) int {
	n := 0
	for _, x := range nodes {
		if x.Type == html.ElementNode || (x.Type == html.TextNode && strings.TrimSpace(x.Data) != "") {
			n++
		}
	}
	return n
}

func holdsTarget(n *html.Node, targets map[*html.Node][]string) bool {
	if _, ok := targets[n]; ok {
		return true
	}
	found := false
	walkVisible(n, func(c *html.Node) bool {
		if _, ok := targets[c]; ok {
			found = true
		}
		return !found
	})
	return found
}

// NoteFor returns the id of the note an href in the document at docPath
// points at.
func (ix *noteIndex) NoteFor(docPath, href string) (string, bool) {
	target, frag, external, err := resolveEntry(docPath, href, ix.entry)
	if external || err != nil || frag == "" {
		return "", false
	}
	if n := ix.byKey[target+"#"+frag]; n != nil && n.id != "" {
		return n.id, true
	}
	return "", false
}

// IsNoteBody reports whether n belongs to a note's extent: the body
// reader leaves it out.
func (ix *noteIndex) IsNoteBody(n *html.Node) bool { return ix.bodies[n] }

// IsNotesDocument reports whether the document at path is a notes
// document some link points into: the body leaves it out.
func (ix *noteIndex) IsNotesDocument(path string) bool { return ix.notesDocs[path] }

// noteView resolves notes while one note is read: its own extent is not
// left out, its backlinks are.
type noteView struct {
	ix   *noteIndex
	own  *note
	skip map[*html.Node]bool
}

func (v *noteView) NoteFor(docPath, href string) (string, bool) { return v.ix.NoteFor(docPath, href) }

func (v *noteView) IsNoteBody(n *html.Node) bool {
	return v.skip[n] || (v.ix.bodies[n] && !slices.Contains(v.own.nodes, n))
}

// noteContainers are block targets whose content, not the element itself,
// is the note.
var noteContainers = map[string]bool{
	elAside: true, elLI: true, elDiv: true, elSection: true, elArticle: true, elDD: true,
	elBlockquote: true, elFooter: true, elTD: true,
}

// Sections builds the notes body: its title is the first heading of the
// first notes document, the notes come in order of first reference, each
// titled with its label. Backlinks are dropped and reported, as is the
// text of notes documents outside every note; links that look like note
// references but have no target are reported.
func (ix *noteIndex) Sections(rc *readContext) (title *Title, notes []*Section) {
	for _, u := range ix.unresolved {
		rc.Rep.warn(WarnUnresolvedNote, u.path, "", u.href)
	}
	for _, a := range ix.ambiguous {
		rc.Rep.warn(WarnAmbiguousNoteLink, a.path, "", a.target)
	}
	title, titleNode := ix.notesTitle(rc)
	notes = make([]*Section, 0, len(ix.notes))
	for _, n := range ix.notes {
		ix.reportGuesses(n, rc.Rep)
		view := &noteView{ix: ix, own: n, skip: ix.backlinks(n, rc.Rep)}
		nrc := *rc
		nrc.Notes = view
		nodes := n.nodes
		if len(nodes) == 1 && nodes[0].Type == html.ElementNode && noteContainers[nodes[0].Data] {
			nodes = children(nodes[0])
		}
		nodes = dropNumberBlock(n, nodes, view.skip, rc.Rep)
		label := &Title{Paragraphs: []*Paragraph{{Inline: []Inline{{Kind: InlineText, Text: n.label}}}}}
		rc.Rep.generated(n.label)
		notes = append(notes, &Section{ID: n.id, Title: label, Items: mapBlocks(n.path, nodes, &nrc)})
	}
	ix.reportUnreferenced(rc.Rep, titleNode)
	return title, notes
}

// reportGuesses reports how a note rests on a guess: each reference that
// was a bare superscript or bracketed label, and text that runs on from an
// inline anchor over more than one block.
func (ix *noteIndex) reportGuesses(n *note, rep *reportBuilder) {
	for _, g := range n.guesses {
		rep.warn(WarnGuessedNote, g.from, n.id, "superscript link to "+g.key)
	}
	if blocks := extentBlocks(n.nodes); n.inline && blocks > 1 {
		rep.warn(WarnGuessedNote, n.path, n.id, fmt.Sprintf("text after an inline anchor, %d blocks", blocks))
	}
}

// notesTitle reads the first heading of the first notes document that
// lies outside every note.
func (ix *noteIndex) notesTitle(rc *readContext) (*Title, *html.Node) {
	for _, path := range ix.order {
		if !ix.notesDocs[path] {
			continue
		}
		var h *html.Node
		walkVisible(ix.roots[path], func(n *html.Node) bool {
			if h != nil || ix.bodies[n] || skipElements[n.Data] {
				return false
			}
			if headingLevel(n) > 0 {
				h = n
				return false
			}
			return true
		})
		if h == nil {
			return nil, nil
		}
		rd := newReader(path, rc, nil)
		line := joinLines(rd.childLines(h))
		if isBlank(line) {
			return nil, nil
		}
		return &Title{Paragraphs: []*Paragraph{{Inline: line}}}, h
	}
	return nil, nil
}

// skipEmptied skips the block that held a dropped link back and now holds
// nothing but brackets: some converters write the link back as [←1] in a
// block of its own.
func skipEmptied(a *html.Node, skip map[*html.Node]bool) {
	b := a.Parent
	for b != nil && b.Type == html.ElementNode && !isBlockElement(b) {
		b = b.Parent
	}
	if b == nil || b.Type != html.ElementNode {
		return
	}
	if strings.Trim(collapse(restText(b, skip)), labelTrim) == "" {
		skip[b] = true
	}
}

// reasonNoteNumber is why a note's number paragraph is dropped.
const reasonNoteNumber = "repeats the note's label"

// dropNumberBlock drops a note's first block when it holds nothing but
// the note's label, brackets and a trailing dot aside: the label is the
// note's title already. The app's EPUB generator writes notes that way.
// A block with an image or other content besides text stays. The backlinks
// in skip are dropped, and reported, already: a block they empty is passed
// over, and their text is no part of the label or of what is reported.
func dropNumberBlock(n *note, nodes []*html.Node, skip map[*html.Node]bool, rep *reportBuilder) []*html.Node {
	for i, x := range nodes {
		if x.Type == html.TextNode && strings.TrimSpace(x.Data) == "" || skip[x] {
			continue
		}
		if x.Type != html.ElementNode || !isBlockElement(x) || !onlyText(x) {
			return nodes
		}
		text := restText(x, skip)
		if trimLabel(text) != trimLabel(n.label) {
			return nodes
		}
		rep.dropText(DropNoteNumber, n.path, text, countWords(text), reasonNoteNumber)
		return nodes[i+1:]
	}
	return nodes
}

// nonTextElements hold content that is no text: pictures, media, formulas
// and tables.
var nonTextElements = map[string]bool{
	elImg: true, elImage: true, elSVG: true, "object": true, "embed": true, "video": true,
	"audio": true, "iframe": true, "canvas": true, "math": true, elTable: true,
}

// onlyText reports whether n holds no element of non-text content.
func onlyText(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (nonTextElements[c.Data] || !onlyText(c)) {
			return false
		}
	}
	return true
}

// restText is the visible text of b without that of the nodes in skip.
func restText(b *html.Node, skip map[*html.Node]bool) string {
	rest := visibleText(b)
	walkVisible(b, func(x *html.Node) bool {
		if skip[x] {
			rest = strings.Replace(rest, visibleText(x), "", 1)
			return false
		}
		return true
	})
	return rest
}

// trimLabel is a note label without spacing, brackets and a trailing dot.
func trimLabel(s string) string {
	return strings.TrimRight(strings.Trim(collapse(s), labelTrim), ".")
}

// backlinks finds the links in a note that lead back to the text and
// reports them dropped.
func (ix *noteIndex) backlinks(n *note, rep *reportBuilder) map[*html.Node]bool {
	skip := map[*html.Node]bool{}
	visit := func(a *html.Node) bool {
		if a.Data != elA || attr(a, "href") == "" {
			return true
		}
		reason := ""
		target, frag, external, err := resolveEntry(n.path, attr(a, "href"), ix.entry)
		switch {
		case hasType(a, typeBacklink):
			reason = reasonBacklinkType
		case !external && err == nil && ix.refAnchors[target+"#"+frag]:
			reason = reasonBacklinkRef
		case !external && backlinkTexts[strings.ToLower(strings.Trim(collapse(visibleText(a)), labelTrim+"\ufe0e\ufe0f"))]:
			reason = reasonBacklinkText
		default:
			return true
		}
		skip[a] = true
		label := visibleText(a)
		rep.dropText(DropBacklink, n.path, label, countWords(label), reason)
		skipEmptied(a, skip)
		return false
	}
	for _, x := range n.nodes {
		if x.Type == html.ElementNode && visit(x) {
			walkVisible(x, visit)
		}
	}
	return skip
}

// isImageElement reports whether n is an image of the text.
func isImageElement(n *html.Node) bool {
	return n.Type == html.ElementNode && (n.Data == elImg || n.Data == elImage || n.Data == elSVG)
}

// reportUnreferenced reports the words and images of each notes document
// outside every note and the notes title.
func (ix *noteIndex) reportUnreferenced(rep *reportBuilder, titleNode *html.Node) {
	for _, path := range ix.order {
		if !ix.notesDocs[path] {
			continue
		}
		var text strings.Builder
		var walk func(n *html.Node)
		walk = func(n *html.Node) {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				switch {
				case ix.bodies[c] || c == titleNode:
				case isImageElement(c):
					rep.drop(DropImage, path, 0, reasonImageOutsideNotes)
				case c.Type == html.TextNode:
					text.WriteString(c.Data)
				case c.Type == html.ElementNode && (htmlBlockTags[c.Data] || c.Data == elBR):
					// Blocks and line breaks part words, as in sourceTokens.
					text.WriteByte(' ')
					walk(c)
					text.WriteByte(' ')
				case c.Type == html.ElementNode && !skipElements[c.Data]:
					walk(c)
				}
			}
		}
		if body := findBody(ix.roots[path]); body != nil {
			walk(body)
		}
		if words := countWords(text.String()); words > 0 {
			rep.dropText(DropUnreferencedNote, path, text.String(), words, reasonUnreferenced)
		}
	}
}
