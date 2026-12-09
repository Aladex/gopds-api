package converter

import (
	"context"
	"encoding/base64"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// previewPortions parses an FB2 document the way the reader's build does
// and renders every portion.
func previewPortions(t *testing.T, fb2 string) []string {
	t.Helper()
	ctx := context.Background()
	doc, _, _, err := ParseFB2CompleteLimited(ctx, []byte(fb2), true, FB2ParseLimits{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	images := previewImagesFor(ctx, doc, testPreviewImagePolicy())
	chunks, err := ChunkPreview(ctx, doc, images, testPreviewPolicy())
	if err != nil {
		t.Fatalf("ChunkPreview: %v", err)
	}
	portions := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		html, err := RenderChunkHTML(chunk, images, testPreviewPolicy())
		if err != nil {
			t.Fatalf("RenderChunkHTML: %v", err)
		}
		portions = append(portions, html)
	}
	return portions
}

var previewNoteAnchor = regexp.MustCompile(`^pv\d+-note-`)

// followPreviewLinks follows every fragment link of every portion to the one
// element of that portion carrying its id, as the reader's note popup does:
// the href, without the '#', equals the id byte for byte. The target's text
// is the element's own; for an empty anchor, which marks the block after it,
// it is the next element's. A link that leads to no element, or to more than
// one, fails the test.
func followPreviewLinks(t *testing.T, portions []string) []followedLink {
	t.Helper()
	var out []followedLink
	for i, portion := range portions {
		root, err := xhtml.Parse(strings.NewReader("<div>" + portion + "</div>"))
		if err != nil {
			t.Fatalf("portion %d: %v", i, err)
		}
		links := findAll(root, func(n *xhtml.Node) bool {
			return n.Data == "a" && strings.HasPrefix(attr(n, "href"), "#")
		})
		for _, a := range links {
			id := strings.TrimPrefix(attr(a, "href"), "#")
			hits := findAll(root, func(n *xhtml.Node) bool { return attr(n, "id") == id })
			if len(hits) != 1 {
				t.Fatalf("portion %d: %q leads to %d elements", i, attr(a, "href"), len(hits))
			}
			target := hits[0]
			if target.Data == "a" && target.FirstChild == nil {
				for target = target.NextSibling; target != nil && target.Type != xhtml.ElementNode; target = target.NextSibling {
				}
			}
			out = append(out, followedLink{label: nodeText(a), target: nodeText(target)})
		}
	}
	return out
}

// portionsText is the text of every portion, in order.
func portionsText(portions []string) string {
	var b strings.Builder
	for _, portion := range portions {
		root, err := xhtml.Parse(strings.NewReader("<div>" + portion + "</div>"))
		if err != nil {
			return err.Error()
		}
		b.WriteString(nodeText(root))
		b.WriteByte(' ')
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// Notes bodies often group their notes: a section «Примечания» and a
// section «Комментарии», each holding the notes as subsections, and the
// groups carry no id. The reader indexed the top-level sections of the
// notes bodies only, so every grouped note link unwrapped and no grouped
// note was shown (492265.fb2: 702 of them).
func TestPreviewGroupedNotesAreShownAndLinked(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="ch1"><title><p>Глава</p></title>
<p>Текст<a l:href="#n_1" type="note">[1]</a>, комментарий<a l:href="#c_1"><sup>{1}</sup></a>, ещё<a l:href="#n_2" type="note">[2]</a>,
второе тело<a l:href="#d_1">†</a> и его группа<a l:href="#e_1">‡</a>.</p>
<p>Снова первое<a l:href="#n_1" type="note">[1]</a>.</p>
</section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>Первое примечание.</p><p>Его второй абзац.</p></section>
<section id="n_2"><title><p>2</p></title><p>Второе примечание.</p></section>
</section>
<section><title><p>Комментарии</p></title>
<p>Вступление к комментариям.</p>
<section id="c_1"><title><p>1</p></title><p>Первый комментарий.</p></section>
</section>
</body>
<body name="notes">
<section id="d_1"><title><p>†</p></title><p>Из второго тела сносок.</p></section>
<section><title><p>Ещё группа</p></title>
<section id="e_1"><title><p>‡</p></title><p>Вложенная во втором теле.</p></section>
</section>
</body></FictionBook>`
	portions := previewPortions(t, fb2)
	wantLinks(t, followPreviewLinks(t, portions),
		"[1]", "1 Первое примечание. Его второй абзац.",
		"{1}", "1 Первый комментарий.",
		"[2]", "2 Второе примечание.",
		"†", "† Из второго тела сносок.",
		"‡", "‡ Вложенная во втором теле.",
		"[1]", "1 Первое примечание. Его второй абзац.",
	)
	// Each cited note once, right after the paragraph that first cites it,
	// in the order it is cited; the groups' own text is cited by nothing.
	const want = "Глава Текст [1] , комментарий {1} , ещё [2] , второе тело † и его группа ‡ . " +
		"1 Первое примечание. Его второй абзац. 1 Первый комментарий. 2 Второе примечание. " +
		"† Из второго тела сносок. ‡ Вложенная во втором теле. Снова первое [1] ."
	if got := portionsText(portions); got != want {
		t.Errorf("reader text:\n%s\nwant:\n%s", got, want)
	}
}

// Two notes may share an id, a nested one too. The first in source order,
// across groups and bodies, is the note; the later one is never shown, so a
// reference has one target. A note id that a main-body section also carries
// leads to the note, as in the EPUB.
func TestPreviewGroupedNotesFirstDuplicateWins(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="shared"><title><p>Глава</p></title>
<p>Двойник<a l:href="#dup" type="note">[д]</a> и общий<a l:href="#shared" type="note">[о]</a>.</p>
</section>
</body>
<body name="notes">
<section><title><p>Первая группа</p></title>
<section id="dup"><title><p>д</p></title><p>Первый с этим именем.</p></section>
</section>
<section><title><p>Вторая группа</p></title>
<section id="dup"><title><p>д</p></title><p>Второй с этим именем.</p></section>
<section id="shared"><title><p>о</p></title><p>Сноска с именем главы.</p></section>
</section>
</body>
<body name="notes">
<section id="dup"><title><p>д</p></title><p>Третий с этим именем.</p></section>
</body></FictionBook>`
	portions := previewPortions(t, fb2)
	wantLinks(t, followPreviewLinks(t, portions),
		"[д]", "д Первый с этим именем.",
		"[о]", "о Сноска с именем главы.",
	)
	text := portionsText(portions)
	for _, other := range []string{"Второй с этим именем.", "Третий с этим именем."} {
		if strings.Contains(text, other) {
			t.Errorf("a later note with a taken id is shown: %q", other)
		}
	}
}

// A fragment may be percent-encoded, the usual spelling of a non-ASCII id.
// It is decoded to find the note or block it names, and the link is written
// with the anchor itself, which the reader's popup compares byte for byte.
func TestPreviewEncodedFragmentsResolve(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="ch1"><title><p>Глава</p></title>
<p>Сноска<a l:href="#n%5F1" type="note">[1]</a>, кириллица<a l:href="#%D1%81%D0%BD1">[с]</a>,
она же<a l:href="#сн1">[с2]</a> и глава<a l:href="#ch%31">выше</a>.</p>
</section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>Закодированная.</p></section>
<section id="сн1"><title><p>с</p></title><p>Кириллическая.</p></section>
</section>
</body></FictionBook>`
	portions := previewPortions(t, fb2)
	wantLinks(t, followPreviewLinks(t, portions),
		"[1]", "1 Закодированная.",
		"[с]", "с Кириллическая.",
		"[с2]", "с Кириллическая.",
		"выше", "Глава",
	)
	for _, l := range findAll(mustParse(t, strings.Join(portions, "")), func(n *xhtml.Node) bool { return n.Data == "a" }) {
		if href := attr(l, "href"); strings.Contains(href, "%") {
			t.Errorf("link %q is written encoded; the popup compares it with the id as is", href)
		}
	}
	if !previewNoteAnchor.MatchString(strings.TrimPrefix(firstHref(t, portions), "#")) {
		t.Errorf("the first link is not a note link: %q", firstHref(t, portions))
	}
}

func mustParse(t *testing.T, html string) *xhtml.Node {
	t.Helper()
	root, err := xhtml.Parse(strings.NewReader("<div>" + html + "</div>"))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func firstHref(t *testing.T, portions []string) string {
	t.Helper()
	links := findAll(mustParse(t, strings.Join(portions, "")), func(n *xhtml.Node) bool {
		return n.Data == "a" && attr(n, "href") != ""
	})
	if len(links) == 0 {
		return ""
	}
	return attr(links[0], "href")
}

// The images of a grouped note the body cites are prepared, so the note
// shows them; those of a grouped note nothing cites are not.
func TestUsedBinariesGroupedNotes(t *testing.T) {
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(fb2Head+`<body>
<section><title><p>Глава</p></title><p>Сноска<a l:href="#n_1" type="note">[1]</a>.</p></section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>С картинкой.</p><image l:href="#cited"/></section>
<section id="n_2"><title><p>2</p></title><p>Без ссылки.</p><image l:href="#uncited"/></section>
</section>
</body>
<binary id="cited" content-type="image/png">iVBORw0KGgo=</binary>
<binary id="uncited" content-type="image/png">iVBORw0KGgo=</binary>
</FictionBook>`), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	used := UsedBinaries(doc)
	if _, ok := used["cited"]; !ok {
		t.Errorf("the image of a cited grouped note is not prepared: %v", used)
	}
	if _, ok := used["uncited"]; ok {
		t.Errorf("the image of an uncited grouped note is prepared: %v", used)
	}
}

// encodedFragmentsFB2 cites blocks and notes through fragments whose decoded
// anchor escapes to more HTML bytes than the fragment as written ('&' is
// "%26" in the source and "&amp;" in the attribute), and through a fragment
// whose spelling as written is itself a block while its decoded spelling is
// a note, so the final render takes the block the draft cannot see.
func encodedFragmentsFB2(padding int) string {
	links := strings.Repeat(`<a l:href="#a%26b">к</a> `, 20) +
		strings.Repeat(`<a l:href="#q%22%3C%3E">к</a> `, 5) +
		strings.Repeat(`<a l:href="#x%41%41%41%41">к</a> `, 5) +
		strings.Repeat(`<a l:href="#n%26%26" type="note">[1]</a> `, 3)
	return fb2Head + `<body>
<section id="a&amp;b"><title><p>Глава</p></title>
<p id="q&quot;&lt;&gt;">Цель с кавычками.</p>
<p id="x%41%41%41%41">Цель, записанная с процентами.</p>
<p>` + strings.Repeat("x", padding) + links + `</p>
<p>Последняя строка.</p>
</section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="n&amp;&amp;"><title><p>1</p></title><p>Сноска с амперсандами.</p></section>
<section id="xAAAA"><title><p>A</p></title><p>Сноска, совпадающая с расшифровкой.</p></section>
</section>
</body></FictionBook>`
}

// The packer sizes a portion by draft renders, which must never be smaller
// than the final render, or a portion packed under the ceiling renders over
// it and the book is refused. A draft cannot know which blocks share the
// portion, so for a fragment it does not resolve it must measure the
// longest href the final render could write for it: the anchor of the
// fragment as written or as decoded, as a note or as a block, escaped as
// the attribute writes it. Measured here directly: the drafts of every
// block of one portion, summed, against that portion's final render.
func TestPreviewDraftBoundsEncodedFragments(t *testing.T) {
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(encodedFragmentsFB2(0)), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	policy := testPreviewPolicy()
	blocks := flattenPreviewBlocks(doc)
	links := newPreviewLinks(doc, blocks, previewNoteKey)
	packer := &previewPacker{doc: doc, policy: policy, links: links}
	inChunk := map[string]bool{}
	var notes []*FB2BodySection
	drafted := 0
	for _, block := range blocks {
		cost, pulled, costErr := packer.draftBlockCost(0, block, inChunk)
		if costErr != nil {
			t.Fatal(costErr)
		}
		drafted += cost
		for _, note := range pulled {
			inChunk[anchorKey(note.ID)] = true
		}
		notes = append(notes, pulled...)
	}
	final, err := RenderChunkHTML(&PreviewChunk{Index: 0, blocks: blocks, notes: notes, links: links}, PreviewImages{}, PreviewPolicy{
		MaxChunkBytes: policy.MaxChunkBytes, MaxTotalBytes: policy.MaxTotalBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if drafted < len(final) {
		t.Errorf("drafts sum to %d bytes, the final render is %d: packing undercounts", drafted, len(final))
	}
	// The fixture is meant to exercise every kind of target.
	targets := map[string]int{}
	for _, l := range followPreviewLinks(t, []string{final}) {
		targets[l.target]++
	}
	for target, n := range map[string]int{
		"Глава":             20,
		"Цель с кавычками.": 5,
		"Цель, записанная с процентами.": 5,
		"1 Сноска с амперсандами.":       3,
	} {
		if targets[target] != n {
			t.Errorf("%d links lead to %q, want %d: %v", targets[target], target, n, targets)
		}
	}
	for _, want := range []string{`href="#pv-a&amp;b"`, `href="#pv-x%41%41%41%41"`, `href="#pv0-note-n&amp;&amp;"`} {
		if !strings.Contains(final, want) {
			t.Errorf("the fixture no longer resolves %s", want)
		}
	}
}

// The same book at the service's own limits, where it was refused: the
// paragraph is padded across the sizes that bring a portion to the 64 KiB
// ceiling, and each portion must render within the ceiling it was packed
// to. Every small ceiling up to past the unpadded book's size is swept
// too. Both sweeps land a block boundary where an undercount overflows.
func TestPreviewEncodedFragmentsPackAtEveryCeiling(t *testing.T) {
	production := PreviewPolicy{MaxChunkBytes: 64 << 10, MaxPortionBytes: 1 << 20, MaxTotalBytes: 96 << 20}
	for padding := 64<<10 - 2400; padding <= 64<<10; padding += 16 {
		if _, err := realPathPortions(t, encodedFragmentsFB2(padding), production); err != nil {
			t.Fatalf("padding %d at the production ceilings: %v", padding, err)
		}
	}
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(encodedFragmentsFB2(0)), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	for ceiling := 200; ceiling < 2600; ceiling++ {
		policy := PreviewPolicy{MaxChunkBytes: ceiling, MaxPortionBytes: 8192, MaxTotalBytes: 1 << 20}
		chunks, err := ChunkPreview(context.Background(), doc, PreviewImages{}, policy)
		if err != nil {
			t.Fatalf("ceiling %d: %v", ceiling, err)
		}
		for _, chunk := range chunks {
			if _, err := RenderChunkHTML(chunk, PreviewImages{}, policy); err != nil {
				t.Fatalf("ceiling %d: %v", ceiling, err)
			}
		}
	}
}

// realPathPortions builds a book's portions as the preview service does:
// the binaries the reader can reach, prepared, then cut and rendered.
func realPathPortions(t *testing.T, fb2 string, policy PreviewPolicy) ([]string, error) {
	t.Helper()
	ctx := context.Background()
	doc, _, _, err := ParseFB2CompleteLimited(ctx, []byte(fb2), true, FB2ParseLimits{})
	if err != nil {
		return nil, err
	}
	prepared, err := BuildPreviewImages(ctx, UsedBinaries(doc), testPreviewImageBase(), testPreviewImagePolicy(), 16<<20)
	if err != nil {
		return nil, err
	}
	images := prepared.Projection()
	chunks, err := ChunkPreview(ctx, doc, images, policy)
	if err != nil {
		return nil, err
	}
	portions := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		html, err := RenderChunkHTML(chunk, images, policy)
		if err != nil {
			return nil, err
		}
		portions = append(portions, html)
	}
	return portions, nil
}

// A grouped note cited through an encoded fragment shows its picture, on
// the service's own path: the image is prepared because the note is
// reachable, and drawn inside that note, once, though cited twice. The
// picture of a grouped note nothing cites is neither prepared nor drawn.
func TestPreviewEncodedGroupedNoteImage(t *testing.T) {
	cited := base64.StdEncoding.EncodeToString(pngPixel(t, 31))
	uncited := base64.StdEncoding.EncodeToString(pngPixel(t, 200))
	fb2 := fb2Head + `<body><section><title><p>Глава</p></title>
<p>Рисунок<a type="note" l:href="#n%5F1">[1]</a> и снова<a type="note" l:href="#n%5F1">[1]</a>.</p></section></body>
<body name="notes"><section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>Пояснение.</p><image l:href="#picture"/></section>
<section id="n_2"><title><p>2</p></title><p>Никем не цитируемая.</p><image l:href="#other"/></section>
</section></body>
<binary id="picture" content-type="image/png">` + cited + `</binary>
<binary id="other" content-type="image/png">` + uncited + `</binary>
</FictionBook>`
	ctx := context.Background()
	doc, _, _, err := ParseFB2CompleteLimited(ctx, []byte(fb2), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := BuildPreviewImages(ctx, UsedBinaries(doc), testPreviewImageBase(), testPreviewImagePolicy(), 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	images := prepared.Projection()
	if _, ok := images.Ordinal("picture"); !ok {
		t.Errorf("the picture of the cited note is not prepared")
	}
	if _, ok := images.Ordinal("other"); ok {
		t.Errorf("the picture of the uncited note is prepared")
	}
	portions, err := realPathPortions(t, fb2, testPreviewPolicy())
	if err != nil {
		t.Fatal(err)
	}
	root := mustParse(t, strings.Join(portions, ""))
	notes := findAll(root, func(n *xhtml.Node) bool { return n.Data == "div" && attr(n, "class") == "preview-note" })
	if len(notes) != 1 || !strings.HasSuffix(attr(notes[0], "id"), "-note-n_1") {
		t.Fatalf("want the one note n_1, got %d notes", len(notes))
	}
	imgs := findAll(root, func(n *xhtml.Node) bool { return n.Data == "img" })
	inNote := findAll(notes[0], func(n *xhtml.Node) bool { return n.Data == "img" })
	if len(imgs) != 1 || len(inNote) != 1 || attr(inNote[0], "src") != images.URL("picture") {
		t.Errorf("want the prepared picture once, inside note n_1: %d images, %d in the note", len(imgs), len(inNote))
	}
	if strings.Contains(nodeText(root), "Никем не цитируемая.") {
		t.Errorf("the uncited note is shown")
	}
}

// competingTargetsFB2 has a fragment whose spelling as written names a
// block of the main body while its decoded spelling names a note. The link
// leads to the block, the spelling as written winning, so the note is cited
// by nothing: it must be neither shown, nor budgeted, nor have its picture
// prepared. Its paragraph is noteText long.
func competingTargetsFB2(t *testing.T, noteText int) string {
	t.Helper()
	picture := base64.StdEncoding.EncodeToString(pngPixel(t, 90))
	return fb2Head + `<body><section><title><p>Глава</p></title>
<p id="x%41">Основной текст <a l:href="#x%41">ссылка</a>.</p>
<p>Ещё раз <a l:href="#x%41">туда же</a>.</p>
</section></body>
<body name="notes"><section><title><p>Примечания</p></title>
<section id="xA"><title><p>N</p></title><p>` + strings.Repeat("n", noteText) + `</p><image l:href="#decoded-note-picture"/></section>
</section></body>
<binary id="decoded-note-picture" content-type="image/png">` + picture + `</binary>
</FictionBook>`
}

// A link has one target, and every part of the reader agrees on it: the
// link is drawn to the block, so the note its decoded spelling names is not
// pulled into the portion, not counted against the ceiling (a large one
// refused the whole book), and its picture is not prepared.
func TestPreviewLinkToBlockPullsNoDecodedNote(t *testing.T) {
	production := PreviewPolicy{MaxChunkBytes: 64 << 10, MaxPortionBytes: 1 << 20, MaxTotalBytes: 96 << 20}
	portions, err := realPathPortions(t, competingTargetsFB2(t, 1<<20), production)
	if err != nil {
		t.Fatalf("a note nothing cites refuses the book: %v", err)
	}
	wantLinks(t, followPreviewLinks(t, portions),
		"ссылка", "Основной текст ссылка .",
		"туда же", "Основной текст ссылка .",
	)
	if text := portionsText(portions); strings.Contains(text, "nnnn") {
		t.Errorf("the note nothing cites is shown")
	}
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(competingTargetsFB2(t, 10)), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := UsedBinaries(doc)["decoded-note-picture"]; ok {
		t.Errorf("the picture of the note nothing cites is prepared")
	}
}

// The notes a portion carries are exactly the notes its links lead to:
// nothing is pulled that no drawn link points at, and no drawn note link
// lacks its note. Checked on every fixture of this file.
func TestPreviewPulledNotesAreTheLinkedNotes(t *testing.T) {
	small := PreviewPolicy{MaxChunkBytes: 700, MaxPortionBytes: 1 << 20, MaxTotalBytes: 96 << 20}
	books := map[string]string{
		"competing targets": competingTargetsFB2(t, 10),
		"encoded fragments": encodedFragmentsFB2(0),
		"grouped notes": fb2Head + `<body><section><title><p>Глава</p></title>
<p>Раз<a l:href="#n_1">[1]</a>, два<a l:href="#n%5F2">[2]</a>.</p><p>Снова<a l:href="#n_1">[1]</a>.</p>
<p>Мимо<a l:href="#nowhere">[?]</a>.</p></section></body>
<body name="notes"><section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>Первое.</p></section>
<section id="n_2"><title><p>2</p></title><p>Второе.</p></section>
<section id="n_3"><title><p>3</p></title><p>Никто не цитирует.</p></section>
</section></body></FictionBook>`,
	}
	for name, fb2 := range books {
		for _, policy := range []PreviewPolicy{testPreviewPolicy(), small} {
			portions, err := realPathPortions(t, fb2, policy)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for i, portion := range portions {
				root := mustParse(t, portion)
				pulled := map[string]bool{}
				for _, n := range findAll(root, func(n *xhtml.Node) bool { return n.Data == "div" && attr(n, "class") == "preview-note" }) {
					pulled[attr(n, "id")] = true
				}
				linked := map[string]bool{}
				for _, a := range findAll(root, func(n *xhtml.Node) bool { return n.Data == "a" }) {
					if id := strings.TrimPrefix(attr(a, "href"), "#"); previewNoteAnchor.MatchString(id) {
						linked[id] = true
					}
				}
				if !maps.Equal(pulled, linked) {
					t.Errorf("%s, ceiling %d, portion %d: notes pulled %v, notes linked %v",
						name, policy.MaxChunkBytes, i, slices.Sorted(maps.Keys(pulled)), slices.Sorted(maps.Keys(linked)))
				}
			}
		}
	}
}

// A link whose target is a block in another portion unwraps, even when its
// decoded spelling names a note this portion carries for another link: the
// portion draws a link only to the target the book gives it, never to a
// look-alike it happens to hold.
func TestPreviewLinkDrawnOnlyToItsTarget(t *testing.T) {
	fb2 := fb2Head + `<body><section><title><p>Глава</p></title>
<p id="x%41">Цель в первой порции.</p>
<p>` + strings.Repeat("Заполнитель. ", 30) + `</p>
<p>Сноска<a l:href="#xA" type="note">[A]</a> и цель<a l:href="#x%41">там</a>.</p>
</section></body>
<body name="notes"><section><title><p>Примечания</p></title>
<section id="xA"><title><p>A</p></title><p>Сноска A.</p></section>
</section></body></FictionBook>`
	portions, err := realPathPortions(t, fb2, PreviewPolicy{MaxChunkBytes: 500, MaxPortionBytes: 1 << 20, MaxTotalBytes: 96 << 20})
	if err != nil {
		t.Fatal(err)
	}
	last := portions[len(portions)-1]
	if !strings.Contains(last, "и цель") || strings.Contains(last, "Цель в первой порции.") {
		t.Fatalf("the fixture must put the block and the citing paragraph in different portions: %d portions", len(portions))
	}
	wantLinks(t, followPreviewLinks(t, portions), "[A]", "A Сноска A.")
}
