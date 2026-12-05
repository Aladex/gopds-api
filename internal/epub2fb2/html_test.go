package epub2fb2

import (
	"errors"
	"strings"
	"testing"
)

// navWithPrefix is a nav document whose body opens with prefix markup and
// then holds an ordinary toc nav.
func navWithPrefix(prefix string) []byte {
	return xhtmlDoc("Оглавление", prefix+`<nav epub:type="toc"><ol><li><a href="ch1.xhtml">Глава</a></li></ol></nav>`)
}

// nested is n div elements, each inside the previous one.
func nested(n int) string {
	return strings.Repeat("<div>", n) + "<p>x</p>" + strings.Repeat("</div>", n)
}

func TestParseHTMLLimitedDepth(t *testing.T) {
	const limit = 32
	// html and body are two levels above the body's content; the p inside
	// the innermost div is one more.
	cases := []struct {
		name string
		body string
		lim  int
		want error
	}{
		{"self-closing divs", strings.Repeat("<div/>", 80), limit, ErrTooLarge},
		{"divs closed by bogus tags", strings.Repeat("<div></bogus>", 80), limit, ErrTooLarge},
		{"at the limit", nested(limit - 3), limit, nil},
		{"one past the limit", nested(limit - 2), limit, ErrTooLarge},
		{"past the parser's own cap", nested(600), DefaultLimits().MaxHTMLDepth, ErrTooLarge},
		{"self-closing past the parser's own cap", strings.Repeat("<div/>", 600), DefaultLimits().MaxHTMLDepth, ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, err := parseHTMLLimited(xhtmlDoc("x", c.body), c.lim)
			if c.want == nil {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				if d := domDepth(root); d != c.lim {
					t.Fatalf("DOM depth = %d, want exactly the limit %d", d, c.lim)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestOpenPackageNavDepth(t *testing.T) {
	for name, prefix := range map[string]string{
		"self-closing divs":         strings.Repeat("<div/>", 80),
		"divs closed by bogus tags": strings.Repeat("<div></bogus>", 80),
	} {
		t.Run(name, func(t *testing.T) {
			files := minimalEPUB3(t, "<p>текст</p>")
			files["OEBPS/nav.xhtml"] = navWithPrefix(prefix)
			lim := DefaultLimits()
			lim.MaxHTMLDepth = 32
			_, err := openBytes(buildEPUB(t, files), lim)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
		})
	}
	t.Run("control", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>текст</p>")
		files["OEBPS/nav.xhtml"] = navWithPrefix(strings.Repeat("<div></div>", 80))
		lim := DefaultLimits()
		lim.MaxHTMLDepth = 32
		p, err := openBytes(buildEPUB(t, files), lim)
		if err != nil || len(p.TOC) != 1 {
			t.Fatalf("err = %v, toc = %+v; want one entry", err, p)
		}
	})
}
