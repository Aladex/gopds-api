package epub2fb2

import "errors"

// Typed refusals. Each error a conversion returns wraps one of these, so a
// caller can tell bad input from a converter failure with errors.Is.
var (
	// ErrNotEPUB means the input is not a readable EPUB package.
	ErrNotEPUB = errors.New("epub2fb2: not an EPUB")
	// ErrDRM means the book's content is encrypted.
	ErrDRM = errors.New("epub2fb2: the book is DRM-protected")
	// ErrTooLarge means the input or the output exceeds a Limits bound.
	ErrTooLarge = errors.New("epub2fb2: too large")
	// ErrUnsafePath means a path in the archive points outside it.
	ErrUnsafePath = errors.New("epub2fb2: unsafe path in the archive")
	// ErrNoText means the book has no readable text.
	ErrNoText = errors.New("epub2fb2: no readable text")
	// ErrNoLanguage means the book declares no language and its text is
	// not Cyrillic, so none can be assumed.
	ErrNoLanguage = errors.New("epub2fb2: no language")
	// ErrSelfCheck means the written FB2 failed the app's own parsers.
	ErrSelfCheck = errors.New("epub2fb2: the result failed the self-check")
)
