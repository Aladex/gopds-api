package epub2fb2

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// testdataFile reads a file of the shared converter's testdata.
func testdataFile(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join("..", "converter", "testdata", name))
}

func TestMeasureCoverage(t *testing.T) {
	book := func(texts ...string) *Book {
		s := &Section{}
		for _, x := range texts {
			s.Items = append(s.Items, text(x))
		}
		return &Book{Body: []*Section{s}}
	}
	cases := map[string]struct {
		source  []string
		dropped int
		book    *Book
		want    Coverage
	}{
		"all carried": {
			[]string{"один", "два"}, 0, book("Один, два."),
			Coverage{SourceWords: 2, MissingSample: []string{}},
		},
		"one missing": {
			[]string{"один", "два", "три"}, 0, book("Один, три."),
			Coverage{SourceWords: 3, MissingWords: 1, MissingSample: []string{"два"}},
		},
		"twice in source, once in book": {
			[]string{"да", "да", "нет"}, 0, book("Да нет"),
			Coverage{SourceWords: 3, MissingWords: 1, MissingSample: []string{"да"}},
		},
		"dropped words are counted apart": {
			[]string{"один"}, 4, book("один"),
			Coverage{SourceWords: 5, DroppedWords: 4, MissingSample: []string{}},
		},
		"notes and titles count": {
			[]string{"глава", "сноска"}, 0,
			&Book{Body: []*Section{{Title: titled("Глава")}}, Notes: []*Section{{Items: []Node{text("Сноска")}}}},
			Coverage{SourceWords: 2, MissingSample: []string{}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := measureCoverage(c.source, c.dropped, wordTokens(bookText(c.book))); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
	t.Run("sample bound", func(t *testing.T) {
		var src []string
		for range 30 {
			src = append(src, "слово")
		}
		got := measureCoverage(src, 0, nil)
		if got.MissingWords != 30 || len(got.MissingSample) != maxMissingSample {
			t.Errorf("got %+v", got)
		}
	})
}

// TestSourceTokens: the source words are the visible text of the body,
// split at block boundaries and line breaks, not at inline markup.
func TestSourceTokens(t *testing.T) {
	root, err := parseDocument(docPath, xhtmlDoc("Заголовок", `<p>Сло<em>во</em> один</p><p>два<br/>три</p>`+
		`<script>скрипт</script><style>стиль</style><template>шаблон</template><div>четыре<div>пять</div></div>`), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"слово", "один", "два", "три", "четыре", "пять"}
	if got := sourceTokens(root); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestWrittenTokens: the words of a written FB2 are those of its bodies,
// joined across inline markup and split at blocks, without the description
// and the binaries. An inline image inside a word joins it, as the source
// words are read across an img.
func TestWrittenTokens(t *testing.T) {
	fb2 := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description><title-info><book-title>Заглавие</book-title></title-info></description>
<body><section><title><p>Глава</p></title><p>Сло<emphasis>во</emphasis> и<a l:href="#n1">1</a></p>` +
		`<p>Конец&#160;&amp;&lt;ещё&gt;</p><p>Ви<image l:href="#i"/>шну</p>` +
		`<poem><stanza><v>Строка</v><v>вторая</v></stanza></poem><p>Ниже</p>текст</section></body>
<body name="notes"><section id="n1"><p>Сноска</p></section></body>
<binary id="a" content-type="image/png">QUJD</binary>
</FictionBook>`)
	got, err := writtenTokens(fb2)
	want := []string{"глава", "слово", "и", "конец", "ещё", "вишну", "строка", "вторая", "ниже", "текст", "сноска"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
	if _, err := writtenTokens([]byte("<FictionBook><body><p>x</body>")); err == nil {
		t.Error("malformed XML read without an error")
	}
}
