package epub2fb2

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"testing"
)

func TestMapSubjects(t *testing.T) {
	codes, unmapped := mapSubjects([]string{
		"Science Fiction", "Фантастика", "Детектив", "Poetry", "  science   fiction ", "Квантовая гастрономия",
	})
	if want := []string{"sf", "detective", "poetry"}; !reflect.DeepEqual(codes, want) {
		t.Errorf("codes = %v, want %v", codes, want)
	}
	if want := []string{"Квантовая гастрономия"}; !reflect.DeepEqual(unmapped, want) {
		t.Errorf("unmapped = %v, want %v", unmapped, want)
	}

	t.Run("compound and raw codes", func(t *testing.T) {
		codes, unmapped := mapSubjects([]string{"Fiction / Science Fiction / General", "sf_fantasy", "prose_contemporary"})
		if want := []string{"sf", "sf_fantasy"}; !reflect.DeepEqual(codes, want) {
			t.Errorf("codes = %v, want %v", codes, want)
		}
		if want := []string{"prose_contemporary"}; !reflect.DeepEqual(unmapped, want) {
			t.Errorf("unmapped = %v, want %v", unmapped, want)
		}
	})
}

// xsdGenres reads the genre enumeration of the committed schema.
func xsdGenres(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "xsd", "FictionBookGenres.xsd"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`<xs:enumeration value="([^"]+)"`).FindAllSubmatch(data, -1) {
		out[string(m[1])] = true
	}
	if len(out) < 100 {
		t.Fatalf("read only %d genres from the schema", len(out))
	}
	return out
}

func TestGenreTableCodesExistInXSD(t *testing.T) {
	enum := xsdGenres(t)
	for code, subjects := range genreSubjects {
		if !enum[code] {
			t.Errorf("subjects %q map to %q, which the schema lacks", subjects, code)
		}
	}
	if !enum[fallbackGenre] {
		t.Errorf("fallback genre %q is not in the schema", fallbackGenre)
	}
	var known, schema []string
	for code := range knownGenreCodes {
		known = append(known, code)
	}
	for code := range enum {
		schema = append(schema, code)
	}
	sort.Strings(known)
	sort.Strings(schema)
	if !reflect.DeepEqual(known, schema) {
		t.Errorf("knownGenreCodes differs from the schema enum:\n known %v\n xsd   %v", known, schema)
	}
}
