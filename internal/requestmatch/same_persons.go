package requestmatch

import (
	"slices"
	"strings"
)

// SamePersons reports whether two author lines name the same people, the
// test a create uses to join an open request. Both empty agree; one empty
// does not. Otherwise every person of a must agree with some person of b, and
// every person of b with some person of a, where two persons agree when either
// one's name rule matches the other's tokens.
//
// The rule is as loose as MatchesName: a surname agrees with any first name
// before it, and an initial may match any word of the other name, the
// surname included, so «М. Булгаков» agrees with «Б. Булгаков». Moderators
// merge what that joins wrongly; see the plan's identity policy.
func SamePersons(a, b []Person) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return everyAgrees(a, b) && everyAgrees(b, a)
}

func everyAgrees(from, to []Person) bool {
	for _, p := range from {
		if !slices.ContainsFunc(to, func(q Person) bool { return personsAgree(p, q) }) {
			return false
		}
	}
	return true
}

func personsAgree(p, q Person) bool {
	return p.MatchesName(strings.Join(q.Tokens, " ")) || q.MatchesName(strings.Join(p.Tokens, " "))
}
