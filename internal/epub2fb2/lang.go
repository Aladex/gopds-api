package epub2fb2

import (
	_ "embed"
	"strings"
)

// iso6392Data is the ISO 639-2 code list of the Library of Congress, kept
// byte for byte; data/SOURCE.md records where it comes from.
//
//go:embed data/ISO-639-2_utf-8.txt
var iso6392Data []byte

// iso6392SHA256 is the sha256 of iso6392Data that data/SOURCE.md records.
const iso6392SHA256 = "42b71885e4dc885559fda5ad059fd81838cf4782cedb5fd08cc3431f7d067371"

// iso6392Fields is the number of fields of a line of the list.
const iso6392Fields = 5

// iso6392NonLanguages are the list's codes that name no language: undetermined,
// several, uncoded and no linguistic content. The reserved qaa-qtz range is
// a single line of the list and so never becomes a code.
//
//nolint:goconst // a data table: its codes are literals that tests repeat on purpose
var iso6392NonLanguages = map[string]bool{"und": true, "mul": true, "mis": true, "zxx": true}

// withdrawnTwoLetter maps two-letter codes ISO 639-1 withdrew, which older
// files still carry, to their current codes.
//
//nolint:goconst // a data table: its codes are literals that tests repeat on purpose
var withdrawnTwoLetter = map[string]string{"iw": "he", "in": "id", "ji": "yi"}

// langTable holds the ISO 639 codes the converter understands.
type langTable struct {
	// toTwo maps every three-letter code, bibliographic or terminology, of a
	// language with a two-letter code to that code.
	toTwo map[string]string
	// twoLetter is the set of two-letter codes.
	twoLetter map[string]bool
	// threeOnly is the set of three-letter codes of languages without a
	// two-letter code.
	threeOnly map[string]bool
}

// langs is the code list, read once.
var langs = parseISO6392(iso6392Data)

// parseISO6392 reads the list into a langTable.
func parseISO6392(data []byte) langTable {
	t := langTable{toTwo: map[string]string{}, twoLetter: map[string]bool{}, threeOnly: map[string]bool{}}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	for _, line := range strings.Split(text, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "|")
		if len(f) != iso6392Fields {
			continue
		}
		bib, term, two := f[0], f[1], f[2]
		if len(bib) != 3 || iso6392NonLanguages[bib] {
			continue
		}
		for _, three := range []string{bib, term} {
			switch {
			case three == "":
			case two != "":
				t.toTwo[three] = two
				t.twoLetter[two] = true
			default:
				t.threeOnly[three] = true
			}
		}
	}
	return t
}

// normalizeLang maps a language tag to the code FB2 carries: the two-letter
// code when the language has one, else its three-letter code with
// twoLetter false. ok is false when the tag names no language.
func normalizeLang(tag string) (code string, twoLetter, ok bool) {
	primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	primary, _, _ = strings.Cut(primary, "_")
	if two, withdrawn := withdrawnTwoLetter[primary]; withdrawn {
		primary = two
	}
	switch {
	case langs.twoLetter[primary]:
		return primary, true, true
	case langs.toTwo[primary] != "":
		return langs.toTwo[primary], true, true
	case langs.threeOnly[primary]:
		return primary, false, true
	}
	return "", false, false
}
