package requestmatch

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// book is a visible Russian book with the author line's name keys.
func book(title string, names ...string) *Book {
	return &Book{ID: 1, Title: title, Lang: "ru", Visible: true, NameKeys: names}
}

func TestMatchStripsSourceTags(t *testing.T) {
	r := NewRequest("Мастер и Маргарита", "Булгаков", "ru", nil)
	tagged := book("Мастер и Маргарита [litres]", "михаил афанасьевич булгаков") //nolint:misspell // a catalog tag
	assert.Equal(t, VerdictName, Match(&r, tagged))
}

func TestMatchInitials(t *testing.T) {
	b := book("Белая гвардия", "михаил булгаков")
	r := NewRequest("Белая гвардия", "М. Булгаков", "ru", nil)
	assert.Equal(t, VerdictName, Match(&r, b))
	r = NewRequest("Белая гвардия", "М.А.Булгаков", "ru", nil)
	assert.Equal(t, VerdictName, Match(&r, book("Белая гвардия", "михаил афанасьевич булгаков")))
	r = NewRequest("Белая гвардия", "Н. Булгаков", "ru", nil)
	assert.Equal(t, VerdictNone, Match(&r, b))
}

func TestMatchWordOrderAndYo(t *testing.T) {
	r := NewRequest("Оккульттрегер", "Сальников Алексей", "ru", nil)
	assert.Equal(t, VerdictName, Match(&r, book("Оккульттрегер", "алексей сальников")))

	ёлка, _ := TitleKey("Ёлка")
	елка, _ := TitleKey("Елка")
	assert.Equal(t, елка, ёлка)
	r = NewRequest("Ёлка", "Пётр Иванов", "", nil)
	assert.Equal(t, VerdictName, Match(&r, book("Елка", "петр иванов")))
}

func TestMatchKeepsVolumes(t *testing.T) {
	r := NewRequest("Война и мир", "Лев Толстой", "ru", nil)
	assert.Equal(t, VerdictNone, Match(&r, book("Война и мир [Том 2]", "лев толстой")))
	assert.Equal(t, VerdictName, Match(&r, book("Война и мир", "лев николаевич толстой")))
}

func TestMatchTranslationsStaySeparate(t *testing.T) {
	b := book("Майстер і Маргарита", "михаил булгаков")
	r := NewRequest("Майстер і Маргарита", "Булгаков", "ru", nil)
	b.Lang = "uk"
	assert.Equal(t, VerdictNone, Match(&r, b))

	r = NewRequest("Майстер і Маргарита", "Булгаков", "", nil)
	assert.Equal(t, VerdictName, Match(&r, b), "a request with no language matches any")

	r = NewRequest("Майстер і Маргарита", "Булгаков", " UK ", nil)
	assert.Equal(t, VerdictName, Match(&r, b), "languages compare folded")
}

func TestMatchByEntity(t *testing.T) {
	king := uuid.New()
	r := NewRequest("Сияние", "Стивен Кинг", "ru", []uuid.UUID{king})
	b := book("Сияние", "stephen king")
	b.EntityIDs = []uuid.UUID{uuid.New(), king}
	assert.Equal(t, VerdictEntity, Match(&r, b))

	b.EntityIDs = []uuid.UUID{uuid.New()}
	assert.Equal(t, VerdictNone, Match(&r, b), "another entity and a name that differs")
}

// authorless is a request without an author, with the author sets of the
// holders read as the matcher reads them.
func authorless(title, lang string, holders ...*Book) Request {
	r := NewRequest(title, "", lang, nil)
	books := make([]Book, 0, len(holders))
	for _, h := range holders {
		books = append(books, *h)
	}
	r.TitleAuthors = TitleAuthorSets(&r, books)
	return r
}

// withEntities links the book's author line to the entities.
func withEntities(b *Book, ids ...uuid.UUID) *Book {
	b.EntityIDs = ids
	return b
}

func TestMatchTitleOnly(t *testing.T) {
	garden := book("Справочник садовода Сибири", "иван петров")
	r := authorless("Справочник садовода Сибири", "ru", garden)
	assert.Equal(t, VerdictTitleOnly, Match(&r, garden))

	verses := book("Стихи", "иван петров")
	r = authorless("Стихи", "ru", verses)
	assert.Equal(t, VerdictNone, Match(&r, verses), "one author, but the title says too little")

	r = NewRequest("Справочник садовода Сибири", "Автор неизвестен", "ru", nil)
	assert.Empty(t, r.Persons, "a placeholder names no one")
	assert.Equal(t, VerdictNone, Match(&r, garden), "the catalog's author sets were not read: unknown")
	r.TitleAuthors = TitleAuthorSets(&r, []Book{*garden})
	assert.Equal(t, VerdictTitleOnly, Match(&r, garden))
}

func TestMatchTitleOnlyNeedsOneAuthorSet(t *testing.T) {
	ivanova := book("Ледяная королева", "анна иванова")
	petrova := book("Ледяная королева", "мария петрова")
	r := authorless("Ледяная королева", "ru", ivanova, petrova)
	assert.Len(t, r.TitleAuthors, 2)
	assert.Equal(t, VerdictNone, Match(&r, ivanova), "a title two authors hold names neither")
	assert.Equal(t, VerdictNone, Match(&r, petrova))

	king := uuid.New()
	first := withEntities(book("Ледяная королева", "stephen king"), king)
	second := withEntities(book("Ледяная королева", "стивен кинг"), king)
	r = authorless("Ледяная королева", "ru", first, second)
	assert.Equal(t, VerdictTitleOnly, Match(&r, first), "one entity under two spellings is one author")
	assert.Equal(t, VerdictTitleOnly, Match(&r, second))

	namesake := withEntities(book("Ледяная королева", "анна иванова"), uuid.New())
	other := withEntities(book("Ледяная королева", "анна иванова"), uuid.New())
	r = authorless("Ледяная королева", "ru", namesake, other)
	assert.Equal(t, VerdictNone, Match(&r, namesake), "every book has entities: two namesakes are two authors")

	unlinked := book("Ледяная королева", "анна иванова")
	r = authorless("Ледяная королева", "ru", namesake, unlinked)
	assert.Equal(t, VerdictTitleOnly, Match(&r, unlinked), "a book without entities: the names decide")
	assert.Equal(t, VerdictTitleOnly, Match(&r, namesake))
	assert.Equal(t, VerdictTitleOnly, Match(&r, other), "names decided the set, so names decide its books")

	english := book("Ледяная королева", "mary smith")
	english.Lang = "en"
	r = authorless("Ледяная королева", "ru", ivanova, english)
	assert.Equal(t, VerdictTitleOnly, Match(&r, ivanova), "another language's book is another book")
	r = authorless("Ледяная королева", "", ivanova, english)
	assert.Equal(t, VerdictNone, Match(&r, ivanova), "a request without a language reads every language")

	hidden := book("Ледяная королева", "мария петрова")
	hidden.Visible = false
	sequel := book("Ледяная королева 2", "мария петрова")
	r = authorless("Ледяная королева", "ru", ivanova, hidden, sequel)
	assert.Equal(t, VerdictTitleOnly, Match(&r, ivanova), "hidden books and other titles hold nothing")

	r = authorless("Ледяная королева", "ru", ivanova)
	assert.Equal(t, VerdictNone, Match(&r, petrova), "a book outside the sets read gets no title-only verdict")

	anonymous := book("Ледяная королева")
	r = authorless("Ледяная королева", "ru", anonymous)
	assert.Equal(t, VerdictNone, Match(&r, anonymous), "a book without authors is no one's")
}

func TestDistinctAuthorSets(t *testing.T) {
	a := book("Х", "Анна Иванова", "Мария Петрова")
	b := book("Х", "мария петрова", "анна иванова", "Мария Петрова")
	assert.Len(t, DistinctAuthorSets([]AuthorSet{AuthorSetOf(a), AuthorSetOf(b)}), 1,
		"the order, the case and a repeat of names do not count")
	assert.True(t, SameAuthors(a, b))
	e := uuid.New()
	assert.True(t, SameAuthors(withEntities(book("Х", "анна иванова"), e), withEntities(book("Х", "anna ivanova"), e)))

	c := book("Х", "анна иванова")
	d := book("Х", "анна иванова", "мария петрова")
	assert.False(t, SameAuthors(c, d), "a co-author makes another set")
	assert.False(t, SameAuthors(book("Х"), book("Х")), "no authors match no one")
	assert.Empty(t, DistinctAuthorSets(nil))
}

func TestMatchHiddenBook(t *testing.T) {
	r := NewRequest("Оккульттрегер", "Алексей Сальников", "ru", nil)
	b := book("Оккульттрегер", "алексей сальников")
	b.Visible = false
	assert.Equal(t, VerdictNone, Match(&r, b))
}

func TestMatchNeedsAGroupableTitle(t *testing.T) {
	r := NewRequest("Без названия", "Иван Петров", "ru", nil)
	assert.Equal(t, VerdictNone, Match(&r, book("Без названия", "иван петров")), "a junk title never matches")
	r = NewRequest("[СИ]", "Иван Петров", "ru", nil)
	assert.Equal(t, VerdictNone, Match(&r, book("[СИ]", "иван петров")))

	// A request read back from storage carries its key as stored: the book
	// side refuses a junk title on its own.
	stored := Request{TitleKey: "без названия", Lang: "ru", Persons: Persons("Иван Петров")}
	assert.Equal(t, VerdictNone, Match(&stored, book("Без названия", "иван петров")))
}

func TestPersons(t *testing.T) {
	keys := func(ps []Person) [][]string {
		var out [][]string
		for _, p := range ps {
			out = append(out, p.Tokens)
		}
		return out
	}
	assert.Equal(t, [][]string{{"илья", "ильф"}, {"евгений", "петров"}}, keys(Persons("Илья Ильф и Евгений Петров")))
	assert.Equal(t, [][]string{{"и", "бунин"}}, keys(Persons("И. Бунин")), "an initial И is not «и»")
	assert.Equal(t, [][]string{{"stephen", "king"}, {"peter", "straub"}}, keys(Persons("Stephen King and Peter Straub")))
	assert.Equal(t, [][]string{{"толстой"}}, keys(Persons("А.Б.В.; Толстой & Неизвестный автор")),
		"a person needs a word of three letters; placeholders drop")
	assert.Empty(t, Persons(""))
	assert.Empty(t, Persons("Коллектив авторов"))
}

func TestPersonMatchesName(t *testing.T) {
	p := Persons("М. А. Булгаков")[0]
	assert.True(t, p.MatchesName("михаил афанасьевич булгаков"))
	assert.True(t, p.MatchesName("Булгаков, Михаил Афанасьевич"), "the name is folded too")
	assert.False(t, p.MatchesName("михаил булгаков"), "every initial needs its word")
	assert.False(t, p.MatchesName(""))
}

func TestSpecificTitle(t *testing.T) {
	for key, want := range map[string]bool{
		"справочник садовода сибири": true,
		"на дне":        false,
		"дети арбата":   true,
		"стихи":         false,
		"оккульттрегер": true,
		"":              false,
	} {
		assert.Equal(t, want, SpecificTitle(key), key)
	}
}
