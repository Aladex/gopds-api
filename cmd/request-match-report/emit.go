package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"gopds-api/database"
	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"
	"gopds-api/internal/requesttext"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// The synthetic requests of the matcher's dry run (plan Task 3.1, Step 6):
// the four variants (a)–(d) of books registered 60 to 30 days ago, so a pass
// over the marks of the last 30 days meets requests filed before them.

const (
	defaultEmitPerVariant = 75
	emitWindowFrom        = 60 * 24 * time.Hour
	emitWindowTo          = 30 * 24 * time.Hour
	// emitFileMode keeps the synthetic requests, titles of the catalog, to
	// their owner.
	emitFileMode = 0o600
)

// EmittedRequest is one synthetic request: what `gopds request-matcher-once
// -file-requests` files (FilerID is set there), with the book it was made
// from.
type EmittedRequest struct {
	Variant      string              `json:"variant"`
	SourceBookID int64               `json:"source_book_id"`
	Request      database.NewRequest `json:"request"`
}

// emitRun loads the catalog and writes the synthetic requests to path.
func emitRun(ctx context.Context, db *pg.DB, chunk int64, path string, perVariant int, progress io.Writer) error {
	c, err := loadCatalog(ctx, db, chunk, progress)
	if err != nil {
		return err
	}
	resolve := func(ctx context.Context, persons []requestmatch.Person) ([]uuid.UUID, error) {
		return database.ResolveAuthorEntities(ctx, db, persons)
	}
	out, err := emitRequests(ctx, c, resolve, time.Now(), perVariant)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(body, '\n'), emitFileMode); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(progress, "wrote %d synthetic requests to %s\n", len(out), path)
	return nil
}

// emitRequests makes perVariant requests of each variant from the eligible
// books registered 60 to 30 days before now, each book standing for one
// variant only (so the variants of one book do not join as votes), the books
// spread over the window. The text is cleaned and keyed as the form will.
func emitRequests(ctx context.Context, c *catalog, resolve func(context.Context, []requestmatch.Person) ([]uuid.UUID, error),
	now time.Time, perVariant int) ([]EmittedRequest, error) {
	from, to := now.Add(-emitWindowFrom), now.Add(-emitWindowTo)
	var window []int
	for i := range c.books {
		b := &c.books[i]
		if !b.Registered.Before(from) && b.Registered.Before(to) && eligible(b) {
			window = append(window, i)
		}
	}
	var out []EmittedRequest
	for k, at := range sampleIndexes(len(window), perVariant*len(variants)) {
		source := &c.books[window[at]]
		variant := variants[k%len(variants)]
		for _, s := range perturb(source) {
			if s.Variant != variant {
				continue
			}
			in, ok, err := cleanRequest(ctx, s, resolve)
			if err != nil {
				return nil, fmt.Errorf("book %d: %w", source.ID, err)
			}
			if ok {
				out = append(out, EmittedRequest{Variant: variant, SourceBookID: source.ID, Request: in})
			}
		}
	}
	return out, nil
}

// cleanRequest is the synthetic request as the form files it; ok is false
// for text the form refuses.
func cleanRequest(ctx context.Context, s synthRequest,
	resolve func(context.Context, []requestmatch.Person) ([]uuid.UUID, error)) (database.NewRequest, bool, error) {
	title, err := requesttext.Title(s.Title)
	if err != nil {
		return database.NewRequest{}, false, nil
	}
	author, err := requesttext.Author(s.Author)
	if err != nil {
		return database.NewRequest{}, false, nil
	}
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		key = ""
	}
	in := database.NewRequest{Title: title, Author: author, Lang: s.Lang, TitleKey: key,
		SearchText: authornorm.SearchKey(title + " " + author)}
	if persons := requestmatch.Persons(author); len(persons) > 0 {
		if in.EntityIDs, err = resolve(ctx, persons); err != nil {
			return in, false, err
		}
	}
	return in, true, nil
}
