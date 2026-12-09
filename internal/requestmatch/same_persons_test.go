package requestmatch

import "testing"

// SamePersons decides whether a create joins an open request (plan Task 2.2,
// A-S1). The loose pairs below are the documented policy, pinned so that a
// stricter helper later shows up as a deliberate test change.
func TestSamePersons(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"", "", true},
		{"", "Иван Петров", false},
		{"Иван Петров", "", false},
		{"Булгаков", "Михаил Булгаков", true},
		{"Михаил Булгаков", "Булгаков", true},
		{"Михаил Булгаков", "Михаил Булгаков", true},
		{"Булгаков Михаил", "Михаил Булгаков", true},
		{"М. Булгаков", "Михаил Булгаков", true},
		{"Николай Булгаков", "Михаил Булгаков", false},
		{"Н. Булгаков", "Михаил Булгаков", false},
		{"Николай Булгаков", "Булгаков", true},
		// The documented looseness: an initial may match the surname.
		{"М. Булгаков", "Б. Булгаков", true},
		{"Михаил Булгаков", "Б. Булгаков", true},
		{"Иван Петров", "Пётр Иванов", false},
		// Every person of each side must agree with one of the other's.
		{"Ильф, Петров", "Илья Ильф, Евгений Петров", true},
		{"Ильф", "Илья Ильф, Евгений Петров", false},
		{"Ильф, Петров", "Ильф", false},
	} {
		if got := SamePersons(Persons(c.a), Persons(c.b)); got != c.want {
			t.Errorf("SamePersons(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
		if got := SamePersons(Persons(c.b), Persons(c.a)); got != c.want {
			t.Errorf("SamePersons(%q, %q) = %v, want %v (not symmetric)", c.b, c.a, got, c.want)
		}
	}
}
