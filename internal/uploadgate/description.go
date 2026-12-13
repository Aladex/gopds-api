package uploadgate

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"gopds-api/internal/epub2fb2"
)

const maxDescriptionDepth = 32

type extractedDescription struct {
	meta       Metadata
	date       string
	coverID    string
	documentID string
}

//nolint:gocyclo,funlen // The description reader is one explicit XML state machine.
func readDescription(fb2 []byte) (extractedDescription, error) {
	dec := xml.NewDecoder(bytes.NewReader(fb2)) // #nosec G709 -- bounded input, strict XML, no entities, depth-capped
	dec.Strict = true
	var out extractedDescription
	var stack []string
	var capture string
	var text strings.Builder
	annotationDepth := -1
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			if len(stack) > maxDescriptionDepth {
				return out, fmt.Errorf("description nesting exceeds %d", maxDescriptionDepth)
			}
			path := strings.Join(stack, "/")
			if strings.HasPrefix(path, "FictionBook/description/") {
				switch path {
				case "FictionBook/description/title-info/author":
					out.meta.Authors = append(out.meta.Authors, Person{})
				case "FictionBook/description/title-info/translator":
					out.meta.Translators = append(out.meta.Translators, Person{})
				case "FictionBook/description/title-info/sequence":
					out.meta.Series = attr(t.Attr, attrName)
					out.meta.SeriesNumber, _ = strconv.Atoi(attr(t.Attr, "number"))
				case "FictionBook/description/title-info/coverpage/image":
					out.coverID = strings.TrimPrefix(strings.TrimSpace(attr(t.Attr, attrHref)), "#")
				}
				if annotationText(path) {
					if annotationDepth < 0 {
						annotationDepth = len(stack)
					}
				} else if descriptionLeaf(path) {
					capture = path
					text.Reset()
				}
			}
		case xml.CharData:
			if annotationDepth >= 0 || capture != "" {
				text.Write([]byte(t))
			}
		case xml.EndElement:
			if len(stack) == 0 {
				return out, fmt.Errorf("unexpected closing element")
			}
			path := strings.Join(stack, "/")
			if path == "FictionBook/description" {
				return out, nil
			}
			if capture == path {
				out.set(path, text.String())
				capture = ""
				text.Reset()
			}
			if annotationDepth == len(stack) {
				out.meta.Annotation = text.String()
				annotationDepth = -1
				text.Reset()
			}
			stack = stack[:len(stack)-1]
		}
	}
	return out, nil
}

func annotationText(path string) bool {
	return strings.HasPrefix(path, "FictionBook/description/title-info/annotation")
}

func descriptionLeaf(path string) bool {
	if annotationText(path) {
		return false
	}
	switch path {
	case "FictionBook/description/title-info/genre",
		"FictionBook/description/title-info/book-title",
		"FictionBook/description/title-info/lang",
		"FictionBook/description/title-info/date",
		"FictionBook/description/document-info/id",
		"FictionBook/description/title-info/author/first-name",
		"FictionBook/description/title-info/author/middle-name",
		"FictionBook/description/title-info/author/last-name",
		"FictionBook/description/title-info/author/nickname",
		"FictionBook/description/title-info/translator/first-name",
		"FictionBook/description/title-info/translator/middle-name",
		"FictionBook/description/title-info/translator/last-name",
		"FictionBook/description/title-info/translator/nickname",
		"FictionBook/description/publish-info/publisher",
		"FictionBook/description/publish-info/year",
		"FictionBook/description/publish-info/isbn":
		return true
	}
	return false
}

//nolint:gocyclo // Each allowed metadata path has an explicit destination.
func (d *extractedDescription) set(path, value string) {
	person := func(people []Person, last bool) *Person {
		if !last || len(people) == 0 {
			return nil
		}
		return &people[len(people)-1]
	}
	author := person(d.meta.Authors, strings.Contains(path, "/author/"))
	translator := person(d.meta.Translators, strings.Contains(path, "/translator/"))
	switch {
	case strings.HasSuffix(path, "/genre"):
		d.meta.Genres = append(d.meta.Genres, value)
	case strings.HasSuffix(path, "/book-title"):
		d.meta.Title = value
	case strings.HasSuffix(path, "/title-info/lang"):
		d.meta.Lang = value
	case strings.HasSuffix(path, "/title-info/date"):
		d.date = value
		d.meta.WorkYear = leadingYear(value)
	case strings.HasSuffix(path, "/document-info/id"):
		d.documentID = value
	case author != nil && strings.HasSuffix(path, "/first-name"):
		author.First = value
	case author != nil && strings.HasSuffix(path, "/middle-name"):
		author.Middle = value
	case author != nil && strings.HasSuffix(path, "/last-name"):
		author.Last = value
	case author != nil && strings.HasSuffix(path, "/nickname"):
		author.Nickname = value
	case translator != nil && strings.HasSuffix(path, "/first-name"):
		translator.First = value
	case translator != nil && strings.HasSuffix(path, "/middle-name"):
		translator.Middle = value
	case translator != nil && strings.HasSuffix(path, "/last-name"):
		translator.Last = value
	case translator != nil && strings.HasSuffix(path, "/nickname"):
		translator.Nickname = value
	case strings.HasSuffix(path, "/publisher"):
		d.meta.Publisher = value
	case strings.HasSuffix(path, "/year"):
		d.meta.Year = value
	case strings.HasSuffix(path, "/isbn"):
		d.meta.ISBN = value
	}
}

func attr(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func annotationParagraphs(s string) []*epub2fb2.Paragraph {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []*epub2fb2.Paragraph{{Inline: []epub2fb2.Inline{{Kind: epub2fb2.InlineText, Text: s}}}}
}
