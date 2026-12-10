package database

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"gopds-api/internal/bookvariants"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Catalog reads for upload processing (plan Task 6.1). They only read the
// catalog: the coordinator never writes it.

// similarCandidateLimit bounds the books a title prefix may bring back before
// the title keys and authors are compared in Go.
const similarCandidateLimit = 200

// VisibleBookByMD5 finds a book readers see (approved, not hidden as a
// duplicate) with these bytes.
func VisibleBookByMD5(ctx context.Context, db pg.DBI, md5 string) (bookID int64, found bool, err error) {
	return FindVisibleBookByMD5(ctx, db, md5)
}

// similarCandidatesQuery finds visible books whose normalized title starts
// with the normalized bare title, newest first, with their authors. The
// pattern is built from immutable functions of a literal, so the planner folds
// it and the prefix uses idx_book_title_search_norm_pattern; LIKE's own
// wildcards in the title are escaped.
const similarCandidatesQuery = `SELECT b.id, b.title, b.lang,
		coalesce((SELECT array_agg(a.full_name ORDER BY a.full_name) FROM opds_catalog_bauthor ba
			JOIN opds_catalog_author a ON a.id = ba.author_id WHERE ba.book_id = b.id), '{}') AS authors,
		coalesce((SELECT array_agg(public.search_normalize(a.full_name)) FROM opds_catalog_bauthor ba
			JOIN opds_catalog_author a ON a.id = ba.author_id WHERE ba.book_id = b.id), '{}') AS normalized_authors
	FROM opds_catalog_book b
	WHERE public.search_normalize(b.title) LIKE
			replace(replace(replace(public.search_normalize(?0), '\', '\\'), '%', '\%'), '_', '\_') || '%'
		AND b.approved AND NOT b.duplicate_hidden
	ORDER BY b.registerdate DESC, b.id DESC
	LIMIT ?1`

func similarCandidateParams(title string) []interface{} {
	return []interface{}{bookvariants.BareTitle(title), similarCandidateLimit}
}

type similarCandidate struct {
	ID                int64
	Title             string
	Lang              string
	Authors           []string `pg:",array"`
	NormalizedAuthors []string `pg:",array"`
}

// SimilarBooks lists visible catalog books an upload may be another edition
// of: the same title key (bookvariants.NormalizeTitle, so trailing tags such
// as «[СИ]» do not count) and at least one shared author, compared by the
// words of search_normalize of the full names, in any order. At most limit,
// newest first.
func SimilarBooks(ctx context.Context, db pg.DBI, title string, authors []string, limit int) ([]models.SimilarBook, error) {
	key, _, _ := bookvariants.NormalizeTitle(title)
	if key == "" || len(authors) == 0 || limit <= 0 {
		return nil, nil
	}
	var normalized []string
	if _, err := db.QueryContext(ctx, &normalized, `SELECT public.search_normalize(n) FROM unnest(?::text[]) AS n`,
		pg.Array(authors)); err != nil {
		return nil, fmt.Errorf("normalizing upload authors: %w", err)
	}
	wanted := map[string]bool{}
	for _, name := range normalized {
		if words := sortedNameWords(name); words != "" {
			wanted[words] = true
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	var candidates []similarCandidate
	if _, err := db.QueryContext(ctx, &candidates, similarCandidatesQuery, similarCandidateParams(title)...); err != nil {
		return nil, fmt.Errorf("finding similar catalog books: %w", err)
	}
	var out []models.SimilarBook
	for _, c := range candidates {
		if candidateKey, _, _ := bookvariants.NormalizeTitle(c.Title); candidateKey != key || !sharesAuthor(c.NormalizedAuthors, wanted) {
			continue
		}
		out = append(out, models.SimilarBook{BookID: c.ID, Title: c.Title, Authors: strings.Join(c.Authors, ", "), Lang: c.Lang})
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// sortedNameWords is a normalized full name as its sorted words, so «Булгаков
// Михаил» and «Михаил Булгаков» are the same author.
func sortedNameWords(name string) string {
	words := strings.Fields(name)
	sort.Strings(words)
	return strings.Join(words, " ")
}

func sharesAuthor(normalized []string, wanted map[string]bool) bool {
	for _, name := range normalized {
		if wanted[sortedNameWords(name)] {
			return true
		}
	}
	return false
}
