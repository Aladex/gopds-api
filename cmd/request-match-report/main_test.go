package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopds-api/database"
	"gopds-api/internal/requestmatch"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sourceTag is a tag the catalog puts after titles of one shop's books.
const sourceTag = "[litres]" //nolint:misspell // a catalog tag

// bulgakov is the author entity of both «Мастер и Маргарита» books.
var bulgakov = uuid.New()

func masterAndMargarita() catBook {
	return catBook{
		ID: 7, Title: "Мастер и Маргарита " + sourceTag, Lang: "ru", EntityIDs: []uuid.UUID{bulgakov},
		NameKeys: []string{"михаил афанасьевич булгаков"}, Display: "Михаил Афанасьевич Булгаков",
	}
}

func TestPerturbations(t *testing.T) {
	b := masterAndMargarita()
	got := perturb(&b)
	assert.Equal(t, []synthRequest{
		{Variant: variantAsStored, Title: "Мастер и Маргарита " + sourceTag, Author: "Михаил Афанасьевич Булгаков", Lang: "ru"},
		{Variant: variantSurname, Title: "мастер и маргарита", Author: "Булгаков", Lang: "ru"},
		{Variant: variantInitialYo, Title: "Мастёр и Маргарита " + sourceTag, Author: "М. Булгаков", Lang: "ru"},
		{Variant: variantNoAuthor, Title: "Мастер и Маргарита " + sourceTag, Author: "", Lang: "ru"},
	}, got)

	b.Title = "Ёлка [СИ] [fb2]"
	got = perturb(&b)
	assert.Equal(t, "ёлка", got[1].Title, "every trailing tag goes, then the case")
	assert.Equal(t, "Елка [СИ] [fb2]", got[2].Title, "ё and е swap both ways")

	b.Title = "Война и мир [Том 2] " + sourceTag
	assert.Equal(t, "война и мир [том 2]", perturb(&b)[1].Title, "a volume bracket stays: it makes another book")

	b.Title = "Ёлка [СИ] [fb2]"
	got = perturb(&b)
	for _, r := range got {
		key, ok := requestmatch.TitleKey(r.Title)
		assert.True(t, ok)
		assert.Equal(t, "елка", key, "every variant keeps the title key")
	}
}

func TestEligible(t *testing.T) {
	b := masterAndMargarita()
	assert.True(t, eligible(&b))
	b.Display = "А. Б."
	assert.False(t, eligible(&b), "no surname to ask by")
	b = masterAndMargarita()
	b.Title = "Без названия"
	assert.False(t, eligible(&b), "a junk title")
}

func TestDropInnerLetter(t *testing.T) {
	assert.Equal(t, "Берлин, Аденаурплатц", dropInnerLetter("Берлин, Аденауэрплатц"), "the middle letter of the longest word")
	assert.Equal(t, "", dropInnerLetter("На дне"), "no word long enough")
}

func TestPercentiles(t *testing.T) {
	values := []float64{10, 1, 9, 2, 8, 3, 7, 4, 6, 5}
	d := distOf(values)
	assert.Equal(t, dist{P50: 5, P95: 10, Max: 10}, d)
	assert.Equal(t, []float64{10, 1, 9, 2, 8, 3, 7, 4, 6, 5}, values, "the input is left as it was")
	assert.Equal(t, dist{}, distOf(nil))
	assert.Equal(t, dist{P50: 4, P95: 4, Max: 4}, distOf([]float64{4}))
}

func TestSampleIndexes(t *testing.T) {
	assert.Equal(t, []int{0, 3, 6, 9}, sampleIndexes(10, 4))
	assert.Equal(t, []int{0, 1, 2}, sampleIndexes(3, 10))
	assert.Empty(t, sampleIndexes(0, 10))
}

// fakeDeps resolve every person to one entity and find each title by itself.
func fakeDeps(c *catalog) deps {
	entity := uuid.New()
	return deps{
		resolve: func(context.Context, []requestmatch.Person) ([]uuid.UUID, error) {
			return []uuid.UUID{entity}, nil
		},
		check: func(_ context.Context, title string, _ []requestmatch.Person, _ string, limit int) ([]database.CatalogHit, error) {
			var hits []database.CatalogHit
			for i := range c.books {
				b := &c.books[i]
				if len(hits) < limit && strings.Contains(dropInnerLetter(b.Title), title) {
					hits = append(hits, database.CatalogHit{BookID: b.ID, Title: b.Title})
				}
			}
			return hits, nil
		},
	}
}

func smallCatalog() *catalog {
	c := newCatalog()
	first := masterAndMargarita()
	c.add(&first)
	c.add(&catBook{ID: 8, Title: "Мастер и Маргарита", Lang: "ru", EntityIDs: []uuid.UUID{bulgakov},
		NameKeys: []string{"михаил булгаков"}, Display: "Михаил Булгаков"})
	c.add(&catBook{ID: 9, Title: "Справочник садовода Сибири", Lang: "ru",
		NameKeys: []string{"иван петров"}, Display: "Иван Петров"})
	c.add(&catBook{ID: 10, Title: "Справочник садовода Сибири", Lang: "ru",
		NameKeys: []string{"петр петров"}, Display: "Пётр Петров"})
	c.add(&catBook{ID: 11, Title: "Стихи", Lang: "ru",
		NameKeys: []string{"николай глазков"}, Display: "Николай Глазков"})
	c.add(&catBook{ID: 12, Title: "Стихи", Lang: "ru",
		NameKeys: []string{"сергей есенин"}, Display: "Сергей Есенин"})
	return c
}

func TestEvaluateFindsTheSourceBook(t *testing.T) {
	c := smallCatalog()
	report, err := evaluate(context.Background(), c, fakeDeps(c), options{sample: 10, fuzzy: 10, forward: 10}, nil)
	require.NoError(t, err)

	assert.Equal(t, 6, report.Books)
	assert.Equal(t, 6, report.Eligible)
	asStored := report.Self[variantAsStored]
	assert.Equal(t, 6, asStored.Requests)
	assert.Equal(t, 1.0, asStored.Recall)
	assert.Equal(t, 2.0, asStored.Candidates.Max, "two editions of the same book")
	assert.Equal(t, 1.0, report.Self[variantSurname].Recall)
	assert.Equal(t, 1.0, report.Self[variantInitialYo].Recall)

	noAuthor := report.Self[variantNoAuthor]
	assert.InDelta(t, 2.0/6, noAuthor.Recall, 1e-9,
		"only «Мастер и Маргарита» has one author; «Стихи» is not specific either")
	assert.Equal(t, titleOnlyStats{
		Requests: 6, SpecificPassed: 4, Unambiguous: 2, Proposed: 2,
		AbsentWrong: 2, AbsentWrongWithoutSpecific: 4,
		Candidates: dist{P50: 2, P95: 2, Max: 2},
	}, report.TitleOnly)

	assert.Equal(t, 6, report.Fuzzy.Requests)
	assert.Equal(t, 1.0, report.Fuzzy.Recall)
	assert.Equal(t, 6, report.Forward.Requests)
	assert.Equal(t, 6, report.Forward.Books)
	assert.Positive(t, report.Forward.Proposals)
}

func TestReportScoresPrecision(t *testing.T) {
	c := smallCatalog()
	report, err := evaluate(context.Background(), c, fakeDeps(c), options{sample: 10, fuzzy: 10, forward: 10}, nil)
	require.NoError(t, err)

	// «Булгаков» finds both editions of one entity: right. «Петров» finds
	// Иван and Пётр Петров: one of the two is another author.
	assert.Equal(t, precisionStats{
		Proposals: 10, Correct: 8, Precision: 0.8,
		Others: 4, OthersCorrect: 2, OthersPrecision: 0.5,
	}, report.Self[variantSurname].Precision[string(requestmatch.VerdictName)])
	assert.Equal(t, precisionStats{
		Proposals: 4, Correct: 4, Precision: 1,
		Others: 2, OthersCorrect: 2, OthersPrecision: 1,
	}, report.Precision[string(requestmatch.VerdictTitleOnly)])
	assert.NotContains(t, report.Precision, string(requestmatch.VerdictEntity), "no verdict, no line")

	var sum precisionStats
	for _, v := range variants {
		p := report.Self[v].Precision[string(requestmatch.VerdictName)]
		sum.Proposals += p.Proposals
		sum.Correct += p.Correct
	}
	assert.Equal(t, sum.Proposals, report.Precision[string(requestmatch.VerdictName)].Proposals)
	assert.Equal(t, sum.Correct, report.Precision[string(requestmatch.VerdictName)].Correct)
}

func TestReportNamesNoBookInJSON(t *testing.T) {
	c := smallCatalog()
	dir := t.TempDir()
	pairs, err := newPairWriter(dir)
	require.NoError(t, err)
	report, err := evaluate(context.Background(), c, fakeDeps(c), options{sample: 10, fuzzy: 10, forward: 10}, pairs)
	require.NoError(t, err)
	require.NoError(t, pairs.Close())

	raw, err := json.Marshal(report)
	require.NoError(t, err)
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &keys))
	assert.Contains(t, keys, "forward_in_memory", "the forward number says it reads no database")
	assert.NotContains(t, keys, "forward")
	for _, word := range []string{"Мастер", "мастер", "Маргарит", "Булгаков", "булгаков", "Справочник", "Петров"} {
		assert.NotContains(t, string(raw), word, "the JSON carries counts only")
	}

	written, err := os.ReadFile(filepath.Join(dir, "pairs-name.tsv"))
	require.NoError(t, err)
	assert.Contains(t, string(written), "Мастер и Маргарита", "titles go only to the samples directory")
	lines := strings.Split(strings.TrimSpace(string(written)), "\n")
	require.Greater(t, len(lines), 1)
	assert.Equal(t, pairHeader, lines[0])
	for _, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		require.Len(t, fields, 8, line)
		assert.NotEqual(t, fields[1], fields[5], "a request's own book is no sample: %s", line)
	}
}
