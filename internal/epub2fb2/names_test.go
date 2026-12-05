package epub2fb2

import "testing"

func TestSplitName(t *testing.T) {
	cases := []struct {
		display, fileAs     string
		first, middle, last string
		guessed             bool
	}{
		{"Лев Толстой", "Толстой, Лев Николаевич", "Лев", "Николаевич", "Толстой", false},
		{"Лев Николаевич Толстой", "", "Лев", "Николаевич", "Толстой", true},
		{"Толстой Лев Николаевич", "", "Лев", "Николаевич", "Толстой", true},
		{"Владимир Сорокин", "", "Владимир", "", "Сорокин", true},
		{"Arthur Conan Doyle", "Doyle, Arthur Conan", "Arthur", "Conan", "Doyle", false},
		{"Arthur Conan Doyle", "", "", "", "Arthur Conan Doyle", true},
		{"Абу Али ибн Сина", "", "", "", "Абу Али ибн Сина", true},
		{"Гомер", "", "", "", "Гомер", false},
		{"Tolstoy Leo", "Tolstoy Leo", "Tolstoy", "", "Leo", true},
		// A particle or a bracket keeps even a two-word name whole.
		{"Ибн Сина", "", "", "", "Ибн Сина", true},
		{"Иван (Крестьянкин)", "", "", "", "Иван (Крестьянкин)", true},
		{"  Владимир   Сорокин ", "", "Владимир", "", "Сорокин", true},
	}
	for _, c := range cases {
		p, guessed := splitName(c.display, c.fileAs)
		want := Person{First: c.first, Middle: c.middle, Last: c.last}
		if p != want || guessed != c.guessed {
			t.Errorf("splitName(%q, %q) = %+v, %v; want %+v, %v", c.display, c.fileAs, p, guessed, want, c.guessed)
		}
	}
}
