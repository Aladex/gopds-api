package uploadgate

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The book's own year (FB2 title-info/date) and the edition's (publish-info
// year) are two fields: the draft shows the first for the uploader to keep,
// fill or clear, and carries the second as the file has it. Years are
// computed from now.

var (
	titleInfoDate = regexp.MustCompile(`(?s)<title-info>.*?<date(?: [^>]*)?>([^<]*)</date>.*?</title-info>`)
	publishYear   = regexp.MustCompile(`(?s)<publish-info>.*?<year>([^<]*)</year>.*?</publish-info>`)
)

func datedFB2(workDate, editionYear string) []byte {
	date := ""
	if workDate != "" {
		date = "<date>" + workDate + "</date>"
	}
	fb2 := gateFB2("Dated", `<p>Body.</p>`, date, nil)
	if editionYear != "" {
		fb2 = strings.Replace(fb2, "</title-info></description>",
			"</title-info><publish-info><year>"+editionYear+"</year></publish-info></description>", 1)
	}
	return []byte(fb2)
}

func match(re *regexp.Regexp, fb2 []byte) (string, bool) {
	m := re.FindSubmatch(fb2)
	if m == nil {
		return "", false
	}
	return string(m[1]), true
}

func years(t *testing.T) (work, edition time.Time) {
	t.Helper()
	now := time.Now()
	return now.AddDate(-160, 0, 0), now.AddDate(-5, 0, 0)
}

func TestCanonicalizeKeepsTheBookYearApartFromTheEdition(t *testing.T) {
	work, edition := years(t)
	got, err := Canonicalize(context.Background(), datedFB2(work.Format(time.DateOnly), edition.Format("2006")), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.WorkYear != work.Format("2006") || got.Meta.Year != edition.Format("2006") {
		t.Fatalf("work year %q, edition year %q; want %s and %s",
			got.Meta.WorkYear, got.Meta.Year, work.Format("2006"), edition.Format("2006"))
	}
	if date, _ := match(titleInfoDate, got.FB2); date != work.Format(time.DateOnly) {
		t.Errorf("title-info date = %q, want the file's own %q", date, work.Format(time.DateOnly))
	}
	if year, _ := match(publishYear, got.FB2); year != edition.Format("2006") {
		t.Errorf("publish-info year = %q, want %s", year, edition.Format("2006"))
	}
}

func TestCanonicalizeReadsABookYearOnlyFromADateThatStartsWithOne(t *testing.T) {
	work, _ := years(t)
	for name, date := range map[string]string{
		"no date":         "",
		"words":           "около " + work.Format("2006"),
		"run-on digits":   work.Format("20060102"),
		"three digits":    work.Format("2006")[1:],
		"a year and more": work.Format("2006") + "/" + work.Format("01"),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Canonicalize(context.Background(), datedFB2(date, ""), testOptions())
			if err != nil {
				t.Fatal(err)
			}
			if got.Meta.WorkYear != "" {
				t.Errorf("work year = %q from date %q, want none", got.Meta.WorkYear, date)
			}
		})
	}
}

// A date written day first, as a tenth of the Librusec sample writes it,
// names its year at the end.
func TestCanonicalizeReadsTheBookYearOfADayFirstDate(t *testing.T) {
	work, _ := years(t)
	for _, date := range []string{work.Format("02.01.2006"), work.Format("2.1.2006"), work.Format("02/01/2006")} {
		got, err := Canonicalize(context.Background(), datedFB2(date, ""), testOptions())
		if err != nil {
			t.Fatal(err)
		}
		if got.Meta.WorkYear != work.Format("2006") {
			t.Errorf("work year = %q from date %q, want %s", got.Meta.WorkYear, date, work.Format("2006"))
		}
	}
}

func TestApplyEditsWritesTheBookYearTheUploaderGave(t *testing.T) {
	work, edition := years(t)
	canonical, err := Canonicalize(context.Background(), datedFB2("", edition.Format("2006")), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.WorkYear = work.Format("2006")
	edits.Year = work.AddDate(1, 0, 0).Format("2006") // not the uploader's to change
	got, err := ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if date, _ := match(titleInfoDate, got.FB2); date != work.Format("2006") {
		t.Errorf("title-info date = %q, want %s", date, work.Format("2006"))
	}
	if got.Meta.WorkYear != work.Format("2006") {
		t.Errorf("work year = %q, want %s", got.Meta.WorkYear, work.Format("2006"))
	}
	if year, _ := match(publishYear, got.FB2); year != edition.Format("2006") || got.Meta.Year != edition.Format("2006") {
		t.Errorf("edition year = %q / %q, want the file's %s", year, got.Meta.Year, edition.Format("2006"))
	}
}

func TestApplyEditsKeepsTheFileDateWhenTheBookYearIsUnchanged(t *testing.T) {
	work, _ := years(t)
	canonical, err := Canonicalize(context.Background(), datedFB2(work.Format(time.DateOnly), ""), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.Title = "Retitled"
	got, err := ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if date, _ := match(titleInfoDate, got.FB2); date != work.Format(time.DateOnly) {
		t.Errorf("title-info date = %q, want the file's own %q", date, work.Format(time.DateOnly))
	}
}

func TestApplyEditsClearsTheBookYear(t *testing.T) {
	work, _ := years(t)
	canonical, err := Canonicalize(context.Background(), datedFB2(work.Format(time.DateOnly), ""), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.WorkYear = ""
	got, err := ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if date, ok := match(titleInfoDate, got.FB2); ok {
		t.Errorf("title-info date = %q, want none", date)
	}
	validateXSD(t, got.FB2)
}

func TestApplyEditsRefusesABookYearThatIsNotAYear(t *testing.T) {
	work, _ := years(t)
	canonical, err := Canonicalize(context.Background(), datedFB2("", ""), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.WorkYear = work.Format("2006")[:2] + "x" + work.Format("2006")[3:]
	_, err = ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	var fields FieldErrors
	if !errors.As(err, &fields) || !hasFieldError(fields, "work_year") {
		t.Fatalf("err = %v, want a work_year field error", err)
	}
}
