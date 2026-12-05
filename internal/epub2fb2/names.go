package epub2fb2

import (
	"strings"
	"unicode"

	"gopds-api/models"
)

// splitName splits an EPUB creator into FB2 name parts. The first rule that
// applies wins:
//
//   - file-as in the form «Фамилия, Имя Отчество» gives the last name before
//     the comma and the given names after it;
//   - a name holding a particle (ибн, van) or a bracket is kept whole as the
//     last name, however many words it has;
//   - three Cyrillic words with a patronymic in the middle read first,
//     middle, last; with the patronymic last they read last, first, middle;
//   - two words read first, last, since dc:creator is the display form;
//   - anything else is kept whole as the last name.
//
// guessed is true for every split made without file-as and for every name
// of several words kept whole, so the reviewer can catch a wrong order
// before it reaches the author layer.
// Word counts of the name shapes splitName reads.
const (
	givenFamily           = 2
	givenPatronymicFamily = 3
)

func splitName(display, fileAs string) (p Person, guessed bool) {
	display = collapse(display)
	if p, ok := splitFileAs(fileAs); ok {
		return p, false
	}
	words := strings.Fields(display)
	if len(words) <= 1 {
		return Person{Last: display}, false
	}
	if strings.ContainsAny(display, "()[]") || hasParticle(words) {
		return Person{Last: display}, true
	}
	switch {
	case len(words) == givenPatronymicFamily && allCyrillic(words) && models.IsPatronymic(words[1]):
		return Person{First: words[0], Middle: words[1], Last: words[2]}, true
	case len(words) == givenPatronymicFamily && allCyrillic(words) && models.IsPatronymic(words[2]):
		return Person{First: words[1], Middle: words[2], Last: words[0]}, true
	case len(words) == givenFamily:
		return Person{First: words[0], Last: words[1]}, true
	}
	return Person{Last: display}, true
}

// splitFileAs reads «Last, First Middle…»; a file-as without a comma, or
// with nothing before it, says nothing of the order.
func splitFileAs(fileAs string) (Person, bool) {
	last, given, ok := strings.Cut(collapse(fileAs), ",")
	last, given = strings.TrimSpace(last), strings.TrimSpace(given)
	if !ok || last == "" {
		return Person{}, false
	}
	p := Person{Last: last}
	if words := strings.Fields(given); len(words) > 0 {
		p.First = words[0]
		p.Middle = strings.Join(words[1:], " ")
	}
	return p, true
}

func hasParticle(words []string) bool {
	for _, w := range words {
		if models.IsNameParticle(w) {
			return true
		}
	}
	return false
}

// allCyrillic reports whether every word is written in Cyrillic letters,
// hyphens and apostrophes aside.
func allCyrillic(words []string) bool {
	for _, w := range words {
		letters := 0
		for _, r := range w {
			switch {
			case unicode.Is(unicode.Cyrillic, r):
				letters++
			case r == '-' || r == '\'' || r == '’':
			default:
				return false
			}
		}
		if letters == 0 {
			return false
		}
	}
	return true
}
