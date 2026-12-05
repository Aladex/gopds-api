package epub2fb2

// Report describes one conversion for the reviewer: what was found, what
// was guessed, what was dropped, and what needs a look.
type Report struct {
	Counts   Counts    `json:"counts"`
	Coverage Coverage  `json:"coverage"`
	Dropped  []Dropped `json:"dropped"`
	Warnings []Warning `json:"warnings"`
}

// Counts are the structures the written FB2 holds.
type Counts struct {
	Sections   int `json:"sections"`
	Paragraphs int `json:"paragraphs"`
	Notes      int `json:"notes"`
	Images     int `json:"images"`
	Poems      int `json:"poems"`
}

// Coverage compares the words of the EPUB's text with the words of the FB2.
// MissingWords counts words neither carried over nor listed as dropped.
type Coverage struct {
	SourceWords   int      `json:"source_words"`
	DroppedWords  int      `json:"dropped_words"`
	MissingWords  int      `json:"missing_words"`
	MissingSample []string `json:"missing_sample"`
}

// Dropped is something of the EPUB left out of the FB2, with the reason.
type Dropped struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Words  int    `json:"words"`
	Reason string `json:"reason"`
}

// Warning flags something guessed or unusual. SectionID names the FB2
// section it concerns, when there is one.
type Warning struct {
	Code      string `json:"code"`
	Path      string `json:"path"`
	SectionID string `json:"section_id"`
	Detail    string `json:"detail"`
}

// Kinds of dropped items.
const (
	DropNav          = "nav"
	DropContentsPage = "contents_page"
	DropImage        = "image"
	DropBacklink     = "backlink"
	// DropCoverPage is the spine document that became the coverpage.
	DropCoverPage = "cover_page"
	// DropUnreferencedNote is the text of a notes document outside every
	// note a link points at.
	DropUnreferencedNote = "unreferenced_note"
	// DropNoteNumber is a note's opening paragraph that only repeats
	// the label its title already carries.
	DropNoteNumber = "note_number"
)

// Warning codes.
const (
	WarnUnmappedSubject = "unmapped_subject"
	WarnFallbackGenre   = "fallback_genre"
	WarnFallbackAuthor  = "fallback_author"
	WarnFallbackTitle   = "fallback_title"
	WarnLangGuessed     = "lang_guessed"
	WarnLangNoTwoLetter = "lang_no_two_letter"
	WarnFixedLayout     = "fixed_layout"
	WarnTOCTitles       = "toc_titles"
	WarnUnresolvedNote  = "unresolved_note"
	// WarnAmbiguousNoteLink is an untyped superscript link to a target
	// outside any notes context: it is kept as text and its target stays
	// where it is.
	WarnAmbiguousNoteLink = "ambiguous_note_link"
	// WarnPossibleContentsPage is a document whose words are mostly links
	// into the book but that nothing else marks as contents: it is kept.
	WarnPossibleContentsPage = "possible_contents_page"
	WarnFrontMatter          = "front_matter"
	WarnBackMatter           = "back_matter"
	WarnGuessedPoem          = "guessed_poem"
	WarnGuessedNameOrder     = "guessed_name_order"
	WarnSeriesIndex          = "series_index"
	WarnDateDropped          = "date_dropped"
	WarnSkippedItemref       = "skipped_itemref"
	WarnTextMissing          = "text_missing"
	// WarnGuessedNote is a note that rests on a guess: a bare superscript
	// link, or text read on from an inline anchor.
	WarnGuessedNote = "guessed_note"
)

// reportBuilder collects dropped items and warnings in the order the
// conversion meets them.
type reportBuilder struct {
	dropped  []Dropped
	warnings []Warning
	// droppedTokens are the words of the dropped text, which the coverage
	// check does not look for in the book.
	droppedTokens []string
	// generatedTokens are the words of text the converter made up, such
	// as a note's title: they prove no source word kept.
	generatedTokens []string
}

// generated records text the converter wrote that no source text holds in
// that place.
func (rb *reportBuilder) generated(text string) {
	rb.generatedTokens = append(rb.generatedTokens, wordTokens(text)...)
}

func (rb *reportBuilder) warn(code, path, sectionID, detail string) {
	rb.warnings = append(rb.warnings, Warning{Code: code, Path: path, SectionID: sectionID, Detail: detail})
}

func (rb *reportBuilder) drop(kind, path string, words int, reason string) {
	rb.dropped = append(rb.dropped, Dropped{Kind: kind, Path: path, Words: words, Reason: reason})
}

// dropText records a drop of text: its words are left out of the
// coverage check.
func (rb *reportBuilder) dropText(kind, path, text string, words int, reason string) {
	rb.drop(kind, path, words, reason)
	rb.droppedTokens = append(rb.droppedTokens, wordTokens(text)...)
}

// report returns what was collected; lists are empty rather than nil, so
// the JSON always holds arrays.
func (rb *reportBuilder) report() Report {
	r := Report{
		Dropped:  append([]Dropped{}, rb.dropped...),
		Warnings: append([]Warning{}, rb.warnings...),
	}
	r.Coverage.MissingSample = []string{}
	return r
}
