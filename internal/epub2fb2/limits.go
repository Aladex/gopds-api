package epub2fb2

// Limits bound the work one conversion may do on hostile input. Sizes are
// counted on bytes actually inflated or produced, never taken from zip
// headers.
type Limits struct {
	// MaxEntries is the most entries the archive may hold.
	MaxEntries int
	// MaxTotalUncompressed is the budget of inflated bytes for every read
	// of the archive together.
	MaxTotalUncompressed int64
	// MaxEntryUncompressed is the most bytes one entry may inflate to.
	MaxEntryUncompressed int64
	// MaxDocumentBytes is the most bytes one XHTML, OPF, NCX or nav
	// document may hold.
	MaxDocumentBytes int64
	// MaxOutputBytes is the most bytes the written FB2 may take.
	MaxOutputBytes int64
	// MaxHTMLDepth is the deepest element nesting a document may have.
	MaxHTMLDepth int
}

// Default limit values; see DefaultLimits.
const (
	defaultMaxEntries           = 10_000
	defaultMaxTotalUncompressed = 512 << 20
	defaultMaxEntryUncompressed = 64 << 20
	defaultMaxDocumentBytes     = 16 << 20
	defaultMaxOutputBytes       = 256 << 20
	defaultMaxHTMLDepth         = 512
)

// DefaultLimits returns limits that fit any real book and stop hostile ones.
func DefaultLimits() Limits {
	return Limits{
		MaxEntries:           defaultMaxEntries,
		MaxTotalUncompressed: defaultMaxTotalUncompressed,
		MaxEntryUncompressed: defaultMaxEntryUncompressed,
		MaxDocumentBytes:     defaultMaxDocumentBytes,
		MaxOutputBytes:       defaultMaxOutputBytes,
		MaxHTMLDepth:         defaultMaxHTMLDepth,
	}
}

// withDefaults fills every zero or negative bound with its default, so a
// caller may set only the bounds it cares about.
func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxEntries <= 0 {
		l.MaxEntries = d.MaxEntries
	}
	if l.MaxTotalUncompressed <= 0 {
		l.MaxTotalUncompressed = d.MaxTotalUncompressed
	}
	if l.MaxEntryUncompressed <= 0 {
		l.MaxEntryUncompressed = d.MaxEntryUncompressed
	}
	if l.MaxDocumentBytes <= 0 {
		l.MaxDocumentBytes = d.MaxDocumentBytes
	}
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = d.MaxOutputBytes
	}
	if l.MaxHTMLDepth <= 0 {
		l.MaxHTMLDepth = d.MaxHTMLDepth
	}
	return l
}
