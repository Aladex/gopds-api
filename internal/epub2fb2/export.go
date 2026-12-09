package epub2fb2

import "strings"

// WordTokens returns lower-cased maximal runs of Unicode letters for coverage checks.
func WordTokens(s string) []string { return wordTokens(s) }

// IsGenreCode reports whether code belongs to the FictionBook 2.0 enumeration.
func IsGenreCode(code string) bool { return knownGenreCodes[code] }

// GenreCodes returns the complete FictionBook 2.0 enumeration.
func GenreCodes() []string { return strings.Fields(schemaGenreCodes) }
