package uploadgate

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"gopds-api/internal/epub2fb2"
	"gopds-api/models"
)

// Person is the public contributor type established by the upload data model.
type Person = models.UploadPerson

// Metadata is the public metadata type established by the upload data model.
type Metadata = models.UploadMetadata

// FieldError identifies one metadata value that normalization rejected or changed.
type FieldError struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func (e FieldError) Error() string { return e.Field + ": " + e.Reason }

// FieldErrors is returned when edited metadata cannot be accepted.
type FieldErrors []FieldError

func (e FieldErrors) Error() string {
	if len(e) == 0 {
		return "metadata is invalid"
	}
	return e[0].Error()
}

// NormalizeMetadata applies the one metadata policy used for extracted values and edits.
//
//nolint:gocritic,gocyclo,funlen // Limits are values in the phase interface; each field has its own policy.
func NormalizeMetadata(m Metadata, lim MetaLimits, genres map[string]bool) (Metadata, []FieldError) {
	lim = ClampLimits(Limits{Meta: lim}).Meta
	var errs []FieldError
	clean := cleanMetadataString
	bounded := func(field, value string, max int) string {
		value = clean(value)
		if utf8.RuneCountInString(value) > max {
			errs = append(errs, FieldError{Field: field, Reason: reasonTooLong})
		}
		return value
	}
	m.Title = bounded(fieldTitle, m.Title, lim.MaxTitleRunes)
	m.Annotation = bounded(fieldAnnotation, m.Annotation, lim.MaxAnnotationRunes)
	m.Series = bounded(fieldSeries, m.Series, lim.MaxSeriesRunes)
	m.Publisher = bounded(fieldPublisher, m.Publisher, lim.MaxPublisherRunes)
	m.ISBN = clean(m.ISBN)
	if len(m.ISBN) > lim.MaxISBNBytes {
		errs = append(errs, FieldError{Field: fieldISBN, Reason: reasonTooLong})
	}
	m.Year = clean(m.Year)
	if m.Year != "" && !fourDigits(m.Year) {
		errs = append(errs, FieldError{Field: fieldYear, Reason: reasonNotYear})
	}
	m.WorkYear = clean(m.WorkYear)
	if m.WorkYear != "" && !fourDigits(m.WorkYear) {
		errs = append(errs, FieldError{Field: fieldWorkYear, Reason: reasonNotYear})
	}
	m.Lang = strings.ToLower(clean(m.Lang))
	if !iso6391[m.Lang] {
		errs = append(errs, FieldError{Field: fieldLang, Reason: "unknown language"})
	}
	if m.SeriesNumber < 0 || m.SeriesNumber > lim.MaxSequenceNumber {
		errs = append(errs, FieldError{Field: fieldSeriesNumber, Reason: "out of range"})
	}
	if len(m.Authors) > lim.MaxAuthors {
		errs = append(errs, FieldError{Field: fieldAuthors, Reason: reasonTooMany})
	}
	if len(m.Translators) > lim.MaxTranslators {
		errs = append(errs, FieldError{Field: fieldTranslators, Reason: reasonTooMany})
	}
	if len(m.Authors)+len(m.Translators) > lim.MaxContributors {
		errs = append(errs, FieldError{Field: fieldContributors, Reason: reasonTooMany})
	}
	m.Authors = normalizePeople(m.Authors, fieldAuthors, clean, lim, &errs)
	m.Translators = normalizePeople(m.Translators, fieldTranslators, clean, lim, &errs)
	if len(m.Genres) > lim.MaxGenres {
		errs = append(errs, FieldError{Field: fieldGenres, Reason: reasonTooMany})
	}
	kept := make([]string, 0, len(m.Genres))
	seen := map[string]bool{}
	for _, genre := range m.Genres {
		genre = strings.ToLower(clean(genre))
		if genre == "" || seen[genre] {
			continue
		}
		seen[genre] = true
		if genres != nil && !genres[genre] {
			errs = append(errs, FieldError{Field: fieldGenres, Reason: "unknown genre " + genre})
			continue
		}
		if !epub2fb2.IsGenreCode(genre) {
			errs = append(errs, FieldError{Field: fieldGenres, Reason: "not in FictionBook 2.0: " + genre})
			continue
		}
		kept = append(kept, genre)
	}
	m.Genres = kept
	if m.Title == "" {
		errs = append(errs, FieldError{Field: fieldTitle, Reason: reasonRequired})
	}
	if len(m.Authors) == 0 {
		errs = append(errs, FieldError{Field: fieldAuthors, Reason: reasonRequired})
	}
	if len(m.Genres) == 0 {
		errs = append(errs, FieldError{Field: fieldGenres, Reason: reasonRequired})
	}
	return m, errs
}

func cleanMetadataString(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	return strings.Join(strings.Fields(norm.NFC.String(s)), " ")
}

//nolint:gocritic // The immutable limits value is intentional.
func normalizePeople(people []Person, field string, clean func(string) string, lim MetaLimits, errs *[]FieldError) []Person {
	out := make([]Person, len(people))
	for i, p := range people {
		p.First, p.Middle, p.Last, p.Nickname = clean(p.First), clean(p.Middle), clean(p.Last), clean(p.Nickname)
		for _, part := range []string{p.First, p.Middle, p.Last, p.Nickname} {
			if utf8.RuneCountInString(part) > lim.MaxNamePartRunes {
				*errs = append(*errs, FieldError{Field: field, Reason: "name part too long"})
				break
			}
		}
		if strings.TrimSpace(p.First+p.Middle+p.Last+p.Nickname) == "" {
			*errs = append(*errs, FieldError{Field: field, Reason: "empty person"})
		}
		full := strings.Join([]string{p.First, p.Middle, p.Last, p.Nickname}, " ")
		if utf8.RuneCountInString(full) > lim.MaxFullNameRunes {
			*errs = append(*errs, FieldError{Field: field, Reason: reasonFullNameTooLong})
		}
		out[i] = p
	}
	return out
}

// reasonNotYear refuses a year that is not four digits.
const reasonNotYear = "not a four-digit year"

// dayFirstDate is a date written day first, 13.12.1866 or 13/12/1866.
var dayFirstDate = regexp.MustCompile(`^\d{1,2}[./]\d{1,2}[./](\d{4})$`)

// leadingYear is the year a free-form FB2 date names, as the book's own
// year: four digits alone or before a hyphen (a W3CDTF date, or one with a
// time after it), or the year of a date written day first; else none. A
// date in words names no year the draft can rely on.
func leadingYear(date string) string {
	date = strings.TrimSpace(date)
	if m := dayFirstDate.FindStringSubmatch(date); len(m) == 2 && fourDigits(m[1]) {
		return m[1]
	}
	if len(date) < yearDigits {
		return ""
	}
	year, rest := date[:yearDigits], date[yearDigits:]
	if !fourDigits(year) || (rest != "" && rest[0] != '-') {
		return ""
	}
	return year
}

func fourDigits(s string) bool {
	if len(s) != yearDigits {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != "0000"
}

// KnownLanguage reports whether code is an ISO 639-1 language code, the
// list an upload's language is checked against; book requests use it too.
func KnownLanguage(code string) bool { return iso6391[code] }

var iso6391 = func() map[string]bool {
	const codes = "aa ab ae af ak am an ar as av ay az ba be bg bh bi bm bn bo br bs ca ce ch co cr cs cu cv cy " +
		"da de dv dz ee el en eo es et eu fa ff fi fj fo fr fy ga gd gl gn gu gv ha he hi ho hr ht hu hy hz " +
		"ia id ie ig ii ik io is it iu ja jv ka kg ki kj kk kl km kn ko kr ks ku kv kw ky la lb lg li ln lo " +
		"lt lu lv mg mh mi mk ml mn mr ms mt my na nb nd ne ng nl nn no nr nv ny oc oj om or os pa pi pl ps " +
		"pt qu rm rn ro ru rw sa sc sd se sg si sk sl sm sn so sq sr ss st su sv sw ta te tg th ti tk tl tn " +
		"to tr ts tt tw ty ug uk ur uz ve vi vo wa wo xh yi yo za zh zu"
	m := map[string]bool{}
	for _, code := range strings.Fields(codes) {
		m[code] = true
	}
	return m
}()
