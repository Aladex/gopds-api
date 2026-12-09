package uploadgate

import (
	"strings"
	"testing"
)

func TestNormalizeMetadata(t *testing.T) {
	genres := map[string]bool{"sf": true}
	base := Metadata{
		Title: "A title", Authors: []Person{{First: "A", Last: "Author"}},
		Lang: "en", Genres: []string{"sf"},
	}
	tests := []struct {
		name      string
		change    func(*Metadata)
		wantTitle string
		wantLang  string
		wantField string
		wantGenre int
	}{
		{name: "bidi and controls", change: func(m *Metadata) { m.Title = "Война\u202eи\x00 мир" }, wantTitle: "Войнаи мир"},
		{name: "NFC", change: func(m *Metadata) { m.Title = "e\u0301" }, wantTitle: "é"},
		{name: "whitespace", change: func(m *Metadata) { m.Title = "  one\n\t two  " }, wantTitle: "one two"},
		{name: "too many authors", change: func(m *Metadata) {
			m.Authors = make([]Person, 11)
			for i := range m.Authors {
				m.Authors[i] = Person{Last: "A"}
			}
		}, wantField: "authors"},
		{name: "full name too long", change: func(m *Metadata) { m.Authors[0].Last = strings.Repeat("л", 129) }, wantField: "authors"},
		{name: "language normalized", change: func(m *Metadata) { m.Lang = "RU" }, wantLang: "ru"},
		{name: "language refused", change: func(m *Metadata) { m.Lang = "xx" }, wantField: "lang"},
		{name: "unknown genre dropped", change: func(m *Metadata) { m.Genres = []string{"sf_heroic", "sf"} }, wantGenre: 1, wantField: "genres"},
		{name: "sequence range", change: func(m *Metadata) { m.SeriesNumber = 10000 }, wantField: "series_number"},
		{name: "title bound", change: func(m *Metadata) { m.Title = strings.Repeat("x", 257) }, wantField: "title"},
		{name: "annotation bound", change: func(m *Metadata) { m.Annotation = strings.Repeat("x", 4001) }, wantField: "annotation"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := base
			m.Authors = append([]Person(nil), base.Authors...)
			m.Genres = append([]string(nil), base.Genres...)
			tc.change(&m)
			got, errs := NormalizeMetadata(m, DefaultLimits().Meta, genres)
			if tc.wantTitle != "" && got.Title != tc.wantTitle {
				t.Errorf("Title = %q, want %q", got.Title, tc.wantTitle)
			}
			if tc.wantLang != "" && got.Lang != tc.wantLang {
				t.Errorf("Lang = %q, want %q", got.Lang, tc.wantLang)
			}
			if tc.wantGenre != 0 && len(got.Genres) != tc.wantGenre {
				t.Errorf("Genres = %v, want %d entries", got.Genres, tc.wantGenre)
			}
			if tc.wantField == "" && len(errs) != 0 {
				t.Fatalf("unexpected field errors: %+v", errs)
			}
			if tc.wantField != "" && !hasFieldError(errs, tc.wantField) {
				t.Errorf("field errors = %+v, want %q", errs, tc.wantField)
			}
		})
	}
}

func hasFieldError(errs []FieldError, field string) bool {
	for _, err := range errs {
		if err.Field == field {
			return true
		}
	}
	return false
}
