package uploadgate

const (
	mib = 1 << 20
	kib = 1 << 10

	fieldDate         = "date"
	fieldYear         = "year"
	fieldWorkYear     = "work_year"
	fieldAuthors      = "authors"
	fieldTranslators  = "translators"
	fieldGenres       = "genres"
	fieldAnnotation   = "annotation"
	fieldTitle        = "title"
	fieldISBN         = "isbn"
	fieldLang         = "lang"
	fieldSeries       = "series"
	fieldSeriesNumber = "series_number"
	fieldPublisher    = "publisher"
	fieldContributors = "contributors"

	attrName        = "name"
	attrID          = "id"
	attrColspan     = "colspan"
	attrRowspan     = "rowspan"
	attrNumber      = "number"
	attrContentType = "content-type"
	attrHref        = "href"
	attrXMLNS       = "xmlns"

	elFictionBook = "FictionBook"
	elBinary      = "binary"
	elSequence    = "sequence"
	elImage       = "image"

	fb2Namespace   = "http://www.gribuser.ru/xml/fictionbook/2.0"
	xlinkNamespace = "http://www.w3.org/1999/xlink"
	mimeJPEG       = "image/jpeg"
	mimePNG        = "image/png"

	reasonTooLong         = "too long"
	reasonTooMany         = "too many"
	reasonDropped         = "dropped"
	reasonTruncated       = "truncated"
	reasonListTruncated   = "list truncated"
	reasonRequired        = "required"
	reasonFullNameTooLong = "full name too long"

	genreUnrecognised = "unrecognised" //nolint:misspell // the FictionBook schema's spelling

	maxMissingSample  = 20
	maxCanonicalDepth = 64
	maxUTF8Bytes      = 4
	jpegQuality       = 85
	yearDigits        = 4
)

// Limits bounds every artifact and every decoded image in the upload gate.
type Limits struct {
	MaxFB2Bytes    int64      `json:"max_fb2_bytes"`
	MaxNodes       int        `json:"max_nodes"`
	MaxBinaries    int        `json:"max_binaries"`
	MaxImageBytes  int64      `json:"max_image_bytes"`
	MaxImagePixels int        `json:"max_image_pixels"`
	MaxImageSide   int        `json:"max_image_side"`
	MaxTotalPixels int64      `json:"max_total_pixels"`
	MaxEPUBBytes   int64      `json:"max_epub_bytes"`
	MaxMOBIBytes   int64      `json:"max_mobi_bytes"`
	Meta           MetaLimits `json:"meta"`
}

// MetaLimits bounds public metadata independently of the book body.
type MetaLimits struct {
	MaxTitleRunes       int `json:"max_title_runes"`
	MaxAnnotationRunes  int `json:"max_annotation_runes"`
	MaxNamePartRunes    int `json:"max_name_part_runes"`
	MaxFullNameRunes    int `json:"max_full_name_runes"`
	MaxAuthors          int `json:"max_authors"`
	MaxTranslators      int `json:"max_translators"`
	MaxContributors     int `json:"max_contributors"`
	MaxSeriesRunes      int `json:"max_series_runes"`
	MaxSequenceNumber   int `json:"max_sequence_number"`
	MaxGenres           int `json:"max_genres"`
	MaxIDBytes          int `json:"max_id_bytes"`
	MaxAttributeBytes   int `json:"max_attribute_bytes"`
	MaxPublisherRunes   int `json:"max_publisher_runes"`
	MaxISBNBytes        int `json:"max_isbn_bytes"`
	MaxReportBytes      int `json:"max_report_bytes"`
	MaxDescriptionBytes int `json:"max_description_bytes"`
}

// DefaultLimits returns the canonical bounds measured against the catalog and
// the preview/conversion envelope. A request may lower these values, never raise them.
//
//nolint:mnd // These are the canonical bounds fixed by the plan and measurements.
func DefaultLimits() Limits {
	return Limits{
		MaxFB2Bytes: 28 * mib, MaxNodes: 60_000, MaxBinaries: 500,
		MaxImageBytes: 4 * mib, MaxImagePixels: 16_000_000, MaxImageSide: 4096,
		MaxTotalPixels: 256_000_000, MaxEPUBBytes: 48 * mib, MaxMOBIBytes: 96 * mib,
		Meta: MetaLimits{
			MaxTitleRunes: 256, MaxAnnotationRunes: 4000,
			MaxNamePartRunes: 64, MaxFullNameRunes: 128,
			MaxAuthors: 10, MaxTranslators: 10, MaxContributors: 24,
			MaxSeriesRunes: 128, MaxSequenceNumber: 9999, MaxGenres: 8,
			MaxIDBytes: 64, MaxAttributeBytes: 64, MaxPublisherRunes: 128,
			MaxISBNBytes: 32, MaxReportBytes: 256 * kib, MaxDescriptionBytes: 64 * kib,
		},
	}
}

// ClampLimits applies the process-wide ceiling to coordinator-supplied limits.
// Zero and negative fields mean the default; no supplied field may raise it.
//
//nolint:gocritic // Limits are values in the phase interface.
func ClampLimits(in Limits) Limits {
	d := DefaultLimits()
	in.MaxFB2Bytes = clampInt64(in.MaxFB2Bytes, d.MaxFB2Bytes)
	in.MaxNodes = clampInt(in.MaxNodes, d.MaxNodes)
	in.MaxBinaries = clampInt(in.MaxBinaries, d.MaxBinaries)
	in.MaxImageBytes = clampInt64(in.MaxImageBytes, d.MaxImageBytes)
	in.MaxImagePixels = clampInt(in.MaxImagePixels, d.MaxImagePixels)
	in.MaxImageSide = clampInt(in.MaxImageSide, d.MaxImageSide)
	in.MaxTotalPixels = clampInt64(in.MaxTotalPixels, d.MaxTotalPixels)
	in.MaxEPUBBytes = clampInt64(in.MaxEPUBBytes, d.MaxEPUBBytes)
	in.MaxMOBIBytes = clampInt64(in.MaxMOBIBytes, d.MaxMOBIBytes)
	in.Meta = clampMetaLimits(in.Meta, d.Meta)
	return in
}

func clampInt(v, ceiling int) int {
	if v <= 0 || v > ceiling {
		return ceiling
	}
	return v
}

func clampInt64(v, ceiling int64) int64 {
	if v <= 0 || v > ceiling {
		return ceiling
	}
	return v
}

//nolint:gocritic // The immutable limits value is intentional.
func clampMetaLimits(in, d MetaLimits) MetaLimits {
	in.MaxTitleRunes = clampInt(in.MaxTitleRunes, d.MaxTitleRunes)
	in.MaxAnnotationRunes = clampInt(in.MaxAnnotationRunes, d.MaxAnnotationRunes)
	in.MaxNamePartRunes = clampInt(in.MaxNamePartRunes, d.MaxNamePartRunes)
	in.MaxFullNameRunes = clampInt(in.MaxFullNameRunes, d.MaxFullNameRunes)
	in.MaxAuthors = clampInt(in.MaxAuthors, d.MaxAuthors)
	in.MaxTranslators = clampInt(in.MaxTranslators, d.MaxTranslators)
	in.MaxContributors = clampInt(in.MaxContributors, d.MaxContributors)
	in.MaxSeriesRunes = clampInt(in.MaxSeriesRunes, d.MaxSeriesRunes)
	in.MaxSequenceNumber = clampInt(in.MaxSequenceNumber, d.MaxSequenceNumber)
	in.MaxGenres = clampInt(in.MaxGenres, d.MaxGenres)
	in.MaxIDBytes = clampInt(in.MaxIDBytes, d.MaxIDBytes)
	in.MaxAttributeBytes = clampInt(in.MaxAttributeBytes, d.MaxAttributeBytes)
	in.MaxPublisherRunes = clampInt(in.MaxPublisherRunes, d.MaxPublisherRunes)
	in.MaxISBNBytes = clampInt(in.MaxISBNBytes, d.MaxISBNBytes)
	in.MaxReportBytes = clampInt(in.MaxReportBytes, d.MaxReportBytes)
	in.MaxDescriptionBytes = clampInt(in.MaxDescriptionBytes, d.MaxDescriptionBytes)
	return in
}
