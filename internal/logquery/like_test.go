package logquery

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"
)

// likeRegexp is the plain meaning of LIKE, which the matcher must keep.
func likeRegexp(pattern string, fold bool) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("(?s)^")
	if fold {
		b.WriteString("(?i)")
	}
	for _, c := range pattern {
		switch c {
		case '%':
			b.WriteString(".*")
		case '_':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return regexp.MustCompile(b.String() + "$")
}

func likeQuery(t testing.TB, op, pattern string) Predicate {
	t.Helper()
	match, err := Compile("message " + op + " '" + strings.ReplaceAll(pattern, "'", "''") + "'")
	if err != nil {
		t.Fatal(err)
	}
	return match
}

func TestLikeKeepsItsMeaning(t *testing.T) {
	check := func(pattern, text string) {
		t.Helper()
		for _, op := range []string{"LIKE", "ILIKE"} {
			want := likeRegexp(pattern, op == "ILIKE").MatchString(text)
			if got := likeQuery(t, op, pattern)(Entry{Message: text}); got != want {
				t.Fatalf("%q %s %q is %v, want %v", text, op, pattern, got, want)
			}
		}
	}
	for _, c := range [][2]string{
		{"", ""}, {"", "a"}, {"%", ""}, {"_", ""}, {"_", "é"}, {"__", "é"}, {"%_", ""}, {"_%_", "a"}, {"_%_", "ab"}, {"a%a", "a"}, {"a%a", "aa"},
		{"%timeout%", "Upstream TIMEOUT"}, {"%a.b%", "axb"}, {"k%", "\u212a!"}, {"%s", "\u017f"}, {"%ß", "ẞ"}, {"ab%b_", "abb"}, {"ab%b_", "abbc"},
		{"%\n%", "a\nb"}, {"a_c", "a\xffc"}, {"a\ufffdc", "a\xffc"}, {"%" + strings.Repeat("_", 70) + "x", strings.Repeat("y", 80) + "x"}, {"σς%", "ΣΣ"},
		{"%" + strings.Repeat("ab_", 40) + "%", strings.Repeat("abc", 50)}, {"%" + strings.Repeat("ab_", 40) + "%", strings.Repeat("abc", 39)},
	} {
		check(c[0], c[1])
	}
	random := rand.New(rand.NewPCG(1, 2))
	pick := func(from []string, n int) string {
		var b strings.Builder
		for range random.IntN(n + 1) {
			b.WriteString(from[random.IntN(len(from))])
		}
		return b.String()
	}
	for range 20000 {
		check(pick([]string{"a", "b", "A", "é", "%", "_", "%", "É"}, 8), pick([]string{"a", "b", "B", "é", "É", "\xff"}, 12))
	}
}

// The time of a comparison must follow the length of the line, whatever the
// pattern is.
func TestLikeCostFollowsTheLine(t *testing.T) {
	line := strings.Repeat("a", 64<<10)
	for name, pattern := range map[string]string{
		"many wildcards":       strings.Repeat("%a", 2000) + "b",
		"wildcards and single": strings.Repeat("%_", 2000) + "b",
		"long near miss":       "%" + strings.Repeat("a", 4000) + "b%",
		"long single near":     "%" + strings.Repeat("a_", 1999) + "b%",
		"middle single":        "%" + strings.Repeat("a", 3990) + "_b%c",
	} {
		for _, op := range []string{"LIKE", "ILIKE"} {
			match := likeQuery(t, op, pattern)
			start := time.Now()
			matched := match(Entry{Message: line})
			took := time.Since(start)
			t.Logf("%s %s: %v", name, op, took)
			if matched || took > 250*time.Millisecond {
				t.Errorf("%s %s took %v (matched %v)", name, op, took, matched)
			}
		}
	}
}
