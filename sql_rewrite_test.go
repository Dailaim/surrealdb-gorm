package surrealdb

import (
	"regexp"
	"testing"
)

func TestRewriteNot(t *testing.T) {
	cases := map[string]string{
		"SELECT * FROM t WHERE NOT name = $p1":                        "SELECT * FROM t WHERE !(name = $p1)",
		"SELECT * FROM t WHERE a = $p1 AND NOT b = $p2 ORDER BY a":    "SELECT * FROM t WHERE a = $p1 AND !(b = $p2) ORDER BY a",
		"SELECT * FROM t WHERE NOT (a = $p1 OR b = $p2) LIMIT 1":      "SELECT * FROM t WHERE !((a = $p1 OR b = $p2)) LIMIT 1",
		"SELECT * FROM t WHERE (NOT a = $p1) OR c = 1":                "SELECT * FROM t WHERE (!(a = $p1)) OR c = 1",
		"SELECT * FROM t WHERE name NOT IN [$p1]":                     "SELECT * FROM t WHERE name NOT IN [$p1]",
		"SELECT * FROM t WHERE x IS NOT NULL":                         "SELECT * FROM t WHERE x IS NOT NULL",
		"SELECT * FROM t WHERE note = 'AND NOT x' AND NOT y = 'a OR'": "SELECT * FROM t WHERE note = 'AND NOT x' AND !(y = 'a OR')",
	}
	for in, want := range cases {
		if got := rewriteNot(in); got != want {
			t.Errorf("rewriteNot(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRewriteLike(t *testing.T) {
	params := map[string]interface{}{"p1": "a%_b", "p2": 42}
	got := rewriteLike("SELECT * FROM t WHERE `name` LIKE $p1 AND x NOT LIKE 'q%' AND y ILIKE $p1 AND n LIKE $p2", params)
	want := "SELECT * FROM t WHERE string::matches(`name`, $like1) AND !string::matches(x, $like2) AND string::matches(y, $like3) AND n LIKE $p2"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if params["like1"] != "(?s)^a.*.b$" || params["like2"] != "(?s)^q.*$" || params["like3"] != "(?si)^a.*.b$" {
		t.Fatalf("unexpected patterns: %v", params)
	}
}

func TestLikePatternToRegex(t *testing.T) {
	cases := []struct {
		pattern, subject string
		match            bool
	}{
		{"abc%", "abcdef", true},
		{"abc%", "xabc", false},
		{"a_c", "abc", true},
		{"a_c", "abbc", false},
		{"a.c", "abc", false}, // regex metacharacters are literal
		{"a.c", "a.c", true},
		{`100\%`, "100%", true},
		{`100\%`, "1000", false},
		{"%(x)%", "a(x)b", true},
		{"line%", "line1\nline2", true},
	}
	for _, c := range cases {
		re := regexp.MustCompile(likePatternToRegex(c.pattern, false))
		if re.MatchString(c.subject) != c.match {
			t.Errorf("LIKE %q on %q: want %v", c.pattern, c.subject, c.match)
		}
	}
	if !regexp.MustCompile(likePatternToRegex("AB%", true)).MatchString("abc") {
		t.Error("ILIKE should be case-insensitive")
	}
}

func TestWidenNullChecks(t *testing.T) {
	cases := map[string]string{
		"WHERE `deleted_at` IS NULL":                           "WHERE (`deleted_at` IS NULL OR `deleted_at` IS NONE)",
		"WHERE `users`.`deleted_at` IS NULL":                   "WHERE (`users`.`deleted_at` IS NULL OR `users`.`deleted_at` IS NONE)",
		"WHERE `name` IS NOT NULL":                             "WHERE (`name` IS NOT NULL AND `name` IS NOT NONE)",
		"WHERE (`deleted_at` IS NULL OR `deleted_at` IS NONE)": "WHERE (`deleted_at` IS NULL OR `deleted_at` IS NONE)",
		"WHERE note = '`x` IS NULL'":                           "WHERE note = '`x` IS NULL'",
		"WHERE roles2 IS NULL AND roles3 = $p1":                "WHERE (roles2 IS NULL OR roles2 IS NONE) AND roles3 = $p1",
		"WHERE t.c IS NOT NULL":                                "WHERE (t.c IS NOT NULL AND t.c IS NOT NONE)",
		"WHERE $p1 IS NULL":                                    "WHERE $p1 IS NULL",
		"WHERE (c IS NULL OR c IS NONE)":                       "WHERE (c IS NULL OR c IS NONE)",
	}
	for in, want := range cases {
		if got := widenNullChecks(in); got != want {
			t.Errorf("widenNullChecks(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRewriteAggregatesAndGroupAll(t *testing.T) {
	cases := map[string]string{
		"SELECT count(*) FROM t LIMIT 1":                  "SELECT count() FROM t GROUP ALL LIMIT 1",
		"SELECT sum(age) FROM t WHERE a = $p1":            "SELECT math::sum(age) FROM t WHERE a = $p1 GROUP ALL",
		"SELECT COUNT(DISTINCT(`name`)) FROM t":           "SELECT array::len(array::distinct(array::group(`name`))) AS count FROM t GROUP ALL",
		"SELECT name, AVG(age) AS a FROM t GROUP BY name": "SELECT name, math::mean(age) AS a FROM t GROUP BY name",
		"SELECT math::max(scores) FROM t":                 "SELECT math::max(scores) FROM t",
		"SELECT * FROM t WHERE note = 'sum(x)'":           "SELECT * FROM t WHERE note = 'sum(x)'",
	}
	for in, want := range cases {
		if got := rewriteSQLText(in, map[string]interface{}{}); got != want {
			t.Errorf("rewriteSQLText(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRewriteInSubqueries(t *testing.T) {
	cases := map[string]string{
		"SELECT * FROM t WHERE name IN (SELECT `name` FROM t WHERE a = 1)": "SELECT * FROM t WHERE name IN (SELECT VALUE `name` FROM t WHERE a = 1)",
		"SELECT * FROM t WHERE name IN (SELECT a, b FROM t)":               "SELECT * FROM t WHERE name IN (SELECT a, b FROM t)",
		"SELECT * FROM t WHERE name IN (SELECT VALUE a FROM t)":            "SELECT * FROM t WHERE name IN (SELECT VALUE a FROM t)",
		"SELECT * FROM t WHERE name IN (SELECT * FROM t)":                  "SELECT * FROM t WHERE name IN (SELECT * FROM t)",
	}
	for in, want := range cases {
		if got := rewriteInLists(in); got != want {
			t.Errorf("rewriteInLists(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}
