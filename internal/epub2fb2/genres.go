package epub2fb2

import (
	"strings"
	"unicode"
)

// fallbackGenre is the genre of a book whose subjects map to none: the
// schema's own code for an unknown genre, which tells the reviewer that the
// genre is still to be set rather than passing off a guess.
const fallbackGenre = "unrecognised" //nolint:misspell // the schema's spelling of the code

// genreSubjects lists, per FB2 genre code, the normalized subjects (see
// normalizeSubject) that map to it. Only plain, common subject words are
// listed; a subject equal to a code needs no entry, and a subject nothing
// here matches is reported as unmapped, never guessed.
//
//nolint:goconst // a data table: its codes are literals that tests repeat on purpose
var genreSubjects = map[string][]string{
	"sf":                {"science fiction", "sci-fi", "scifi", "фантастика", "научная фантастика"},
	"sf_fantasy":        {"fantasy", "фэнтези", "фентези"},
	"sf_horror":         {"horror", "ужасы", "ужасы и мистика"},
	"detective":         {"detective fiction", "mystery", "mysteries", "детектив", "детективы"},
	"det_crime":         {"crime", "crime fiction", "криминальный детектив"},
	"thriller":          {"thrillers", "suspense", "триллер", "триллеры"},
	"poetry":            {"poems", "verse", "поэзия", "стихи", "стихотворения"},
	"prose_classic":     {"classics", "classic", "classic literature", "классика", "классическая проза", "классическая литература"},
	"prose_rus_classic": {"русская классика", "русская классическая проза"},
	"prose_history":     {"historical fiction", "историческая проза", "исторический роман"},
	"love_contemporary": {"romance", "любовный роман", "любовные романы", "романтика"},
	"adventure":         {"adventures", "adventure stories", "приключения"},
	"humor":             {"humour", "юмор"}, //nolint:misspell // a British spelling readers use as a subject
	"children":          {"children's literature", "juvenile fiction", "детская литература"},
	"child_tale":        {"fairy tales", "сказки", "сказка"},
	"short_story":       {"short stories", "рассказы", "рассказ"},
	"dramaturgy":        {"drama", "plays", "драматургия", "пьесы", "пьеса"},
	"nonfiction":        {"non-fiction", "нон-фикшн", "документальная литература"},
	"nonf_biography": {
		"biography", "biography & autobiography", "autobiography", "memoir", "memoirs",
		"биография", "биографии", "мемуары", "биографии и мемуары",
	},
	"nonf_publicism": {"публицистика", "journalism"},
	"sci_history":    {"history", "история"},
	"sci_philosophy": {"philosophy", "философия"},
	"psy_generic":    {"psychology", "психология"},
	"religion":       {"религия"},
	"antique_myths":  {"mythology", "мифы", "мифология"},
	"essays":         {"essay", "эссе"},
	"sci_politics":   {"politics", "political science", "политика"},
	"ref_dict":       {"dictionaries", "словари", "словарь"},
	"ref_ref":        {"справочники", "справочник"},
	"computers":      {"компьютеры"},
	"sci_linguistic": {"linguistics", "лингвистика", "языкознание"},
}

// genreTable is genreSubjects turned around: subject to code.
var genreTable = func() map[string]string {
	m := map[string]string{}
	for code, subjects := range genreSubjects {
		for _, s := range subjects {
			m[s] = code
		}
	}
	return m
}()

// schemaGenreCodes is the FictionBook 2.0 genre enumeration, spelled as the
// schema spells it.
//
//nolint:misspell // codes are the schema's own spelling
const schemaGenreCodes = `
accounting adv_animal adv_geo adv_history adv_maritime adv_western adventure antique antique_ant
antique_east antique_european antique_myths antique_russian aphorism_quote architecture_book
auto_regulations banking beginning_authors child_adv child_det child_education child_prose child_sf
child_tale child_verse children cinema_theatre city_fantasy comp_db comp_hard comp_osnet
comp_programming comp_soft comp_www computers design det_action det_classic det_crime det_espionage
det_hard det_history det_irony det_police det_political detective dragon_fantasy dramaturgy
economics essays fantasy_fight foreign_action foreign_adventure foreign_antique foreign_business
foreign_children foreign_comp foreign_contemporary foreign_contemporary_lit foreign_desc
foreign_detective foreign_dramaturgy foreign_edu foreign_fantasy foreign_home foreign_humor
foreign_language foreign_love foreign_novel foreign_other foreign_poetry foreign_prose
foreign_psychology foreign_publicism foreign_religion foreign_sf geo_guides geography_book
global_economy historical_fantasy home home_cooking home_crafts home_diy home_entertain home_garden
home_health home_pets home_sex home_sport humor humor_anecdote humor_fantasy humor_prose
humor_verse industries job_hunting literature_18 literature_19 literature_20 love_contemporary
love_detective love_erotica love_fantasy love_history love_sf love_short magician_book management
marketing military_special music_dancing narrative newspapers nonf_biography nonf_criticism
nonf_publicism nonfiction org_behavior paper_work pedagogy_book periodic personal_finance poetry
popadanec popular_business prose_classic prose_counter prose_history prose_military
prose_rus_classic prose_su_classics psy_alassic psy_childs psy_generic psy_personal
psy_sex_and_family psy_social psy_theraphy real_estate ref_dict ref_encyc ref_guide ref_ref
reference religion religion_esoterics religion_rel religion_self russian_contemporary
russian_fantasy sci_biology sci_chem sci_culture sci_history sci_juris sci_linguistic sci_math
sci_medicine sci_philosophy sci_phys sci_politics sci_religion sci_tech science sf sf_action
sf_cyberpunk sf_detective sf_fantasy sf_heroic sf_history sf_horror sf_humor sf_social sf_space
short_story sketch small_business sociology_book stock thriller upbringing_book vampire_book
visual_arts unrecognised
`

// knownGenreCodes holds the schema's genre codes; a subject that already is
// one, as in EPUBs made from FB2, is taken as is.
var knownGenreCodes = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields(schemaGenreCodes) {
		m[c] = true
	}
	return m
}()

// minCompoundParts is the fewest parts a subject split at separators must
// have to be read part by part.
const minCompoundParts = 2

// mapSubjects maps dc:subject values to genre codes in order of first
// appearance, without repeats. A compound subject («Fiction / Science
// Fiction / General», «Фантастика, Боевик») is tried whole, then by its
// parts from the most specific one. Subjects that map to nothing are
// returned as they were given.
func mapSubjects(subjects []string) (codes, unmapped []string) {
	seen := map[string]bool{}
	for _, subject := range subjects {
		found := subjectCodes(subject)
		if len(found) == 0 {
			unmapped = append(unmapped, collapse(subject))
			continue
		}
		for _, code := range found {
			if !seen[code] {
				seen[code] = true
				codes = append(codes, code)
			}
		}
	}
	return codes, unmapped
}

// subjectCodes returns the codes one subject maps to.
func subjectCodes(subject string) []string {
	if code := lookupSubject(subject); code != "" {
		return []string{code}
	}
	parts := strings.FieldsFunc(subject, func(r rune) bool {
		return r == '/' || r == ',' || r == ';' || r == '|'
	})
	if len(parts) < minCompoundParts {
		return nil
	}
	var codes []string
	for i := len(parts) - 1; i >= 0; i-- {
		if code := lookupSubject(parts[i]); code != "" {
			codes = append(codes, code)
		}
	}
	return codes
}

// lookupSubject maps one subject or subject part: a genre code as it is,
// else through the table.
func lookupSubject(s string) string {
	norm := normalizeSubject(s)
	if knownGenreCodes[norm] {
		return norm
	}
	return genreTable[norm]
}

// normalizeSubject lower-cases a subject, joins whitespace runs and trims
// punctuation at its ends.
func normalizeSubject(s string) string {
	s = strings.ToLower(collapse(s))
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
}
