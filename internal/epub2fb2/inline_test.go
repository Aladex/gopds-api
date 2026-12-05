package epub2fb2

import "testing"

func TestReadDocumentInline(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"em", `<p><em>x</em></p>`, "<i>x</i>"},
		{"i", `<p><i>x</i></p>`, "<i>x</i>"},
		{"cite", `<p><cite>x</cite></p>`, "<i>x</i>"},
		{"italic style", `<p><span style="font-style: italic">x</span></p>`, "<i>x</i>"},
		{"italic class", `<p><span class="calibre5 italic">x</span></p>`, "<i>x</i>"},
		{"b", `<p><b>x</b></p>`, "<b>x</b>"},
		{"strong", `<p><strong>x</strong></p>`, "<b>x</b>"},
		{"bold class", `<p><span class="bold">x</span></p>`, "<b>x</b>"},
		{"bold style", `<p><span style="font-weight:700">x</span></p>`, "<b>x</b>"},
		{"s", `<p><s>x</s></p>`, "<s>x</s>"},
		{"del", `<p><del>x</del></p>`, "<s>x</s>"},
		{"sup", `<p>x<sup>2</sup></p>`, "x<sup>2</sup>"},
		{"sub", `<p>H<sub>2</sub>O</p>`, "H<sub>2</sub>O"},
		{"code", `<p><code>x</code></p>`, "<code>x</code>"},
		{"tt", `<p><tt>x</tt></p>`, "<code>x</code>"},
		{"kbd", `<p><kbd>x</kbd></p>`, "<code>x</code>"},
		{"nested", `<p><b>жир <i>курсив</i></b></p>`, "<b>жир <i>курсив</i></b>"},
		{"external link", `<p><a href="https://example.com/x">сайт</a></p>`, "<a https://example.com/x>сайт</a>"},
		{"mailto", `<p><a href="mailto:a@example.com">почта</a></p>`, "почта"},
		{"internal link", `<p><a href="ch2.xhtml#x">глава</a></p>`, "глава"},
		{"whitespace", "<p>  a \n\t b  <i> c </i> d </p>", "a b <i>c</i> d"},
		{"nbsp kept", `<p>a&nbsp;b&nbsp;</p>`, "a b "},
		{"speech dash en space", "<p>— Да</p>", "— Да"},
		{"empty formatting dropped", `<p>a<b> </b>b</p>`, "a b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := readBody(t, newTestContext(t), c.body)
			got := dumpFlow(&f)
			if len(got) != 1 || got[0] != "p:"+c.want {
				t.Errorf("flow = %q, want [p:%s]", got, c.want)
			}
		})
	}
}
