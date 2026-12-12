package main

import (
	"reflect"
	"testing"
)

func TestParsePathRef(t *testing.T) {
	cases := []struct {
		in   string
		want PathRef
	}{
		{"3:/Movies", PathRef{Disk: "3", Path: "/Movies"}},
		{"3:", PathRef{Disk: "3", Path: "/"}},
		{"3:/", PathRef{Disk: "3", Path: "/"}},
		{"3:Movies", PathRef{Disk: "3", Path: "/Movies"}},
		{"3:/Movies/", PathRef{Disk: "3", Path: "/Movies"}},
		{"3:/Movies/2024//", PathRef{Disk: "3", Path: "/Movies/2024"}},
		{`WD 4TB #3:/Movies/2024`, PathRef{Disk: "WD 4TB #3", Path: "/Movies/2024"}},
		{`NAS:/backup/db`, PathRef{Disk: "NAS", Path: "/backup/db"}},
		{`3:\Movies\2024`, PathRef{Disk: "3", Path: "/Movies/2024"}},
	}
	for _, c := range cases {
		got, err := parsePathRef(c.in)
		if err != nil {
			t.Fatalf("parsePathRef(%q): %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("parsePathRef(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestParsePathRefErrors(t *testing.T) {
	for _, in := range []string{"", "3", "/Movies", ":/Movies", "   :/x"} {
		if _, err := parsePathRef(in); err == nil {
			t.Errorf("parsePathRef(%q) should fail", in)
		}
	}
}

func TestJoinRoot(t *testing.T) {
	cases := []struct{ root, rel, want string }{
		{"/mnt/wd", "/", "/mnt/wd"},
		{"/mnt/wd/", "/Movies", "/mnt/wd/Movies"},
		{"/mnt/wd", "/Movies/2024", "/mnt/wd/Movies/2024"},
		{`D:\Media`, "/Movies", "D:/Media/Movies"},
		{"/", "/Movies", "/Movies"},
	}
	for _, c := range cases {
		if got := joinRoot(c.root, c.rel); got != c.want {
			t.Errorf("joinRoot(%q, %q) = %q, want %q", c.root, c.rel, got, c.want)
		}
	}
}

func TestParsePattern(t *testing.T) {
	cases := []struct {
		in   string
		want Pattern
	}{
		{
			// The longest literal run is ".mkv", which the trigram index can
			// look up directly.
			in:   "*.mkv",
			want: Pattern{Raw: "*.mkv", NameGlobs: []string{"*.mkv"}, FTSTerms: []string{".mkv"}},
		},
		{
			in:   "Movies/*.srt",
			want: Pattern{Raw: "Movies/*.srt", PathGlobs: []string{"Movies/*.srt"}, FTSTerms: []string{"Movies/"}},
		},
		{
			in:   "holiday",
			want: Pattern{Raw: "holiday", FTSTerms: []string{"holiday"}},
		},
		{
			in:   "ab",
			want: Pattern{Raw: "ab", Likes: []string{"ab"}},
		},
		{
			in:   `"season 3"`,
			want: Pattern{Raw: `"season 3"`, FTSTerms: []string{"season 3"}},
		},
		{
			in:   "report*.pdf 2024",
			want: Pattern{Raw: "report*.pdf 2024", NameGlobs: []string{"report*.pdf"}, FTSTerms: []string{"report", "2024"}},
		},
		{
			// A character class contributes no literal run, so the glob alone
			// has to do the work.
			in:   "[abc]*.log",
			want: Pattern{Raw: "[abc]*.log", NameGlobs: []string{"[abc]*.log"}, FTSTerms: []string{".log"}},
		},
		{
			// Three characters is enough for a trigram lookup.
			in:   "*.7z",
			want: Pattern{Raw: "*.7z", NameGlobs: []string{"*.7z"}, FTSTerms: []string{".7z"}},
		},
		{
			// Every literal run is shorter than three characters, so there is
			// nothing to look up in the index.
			in:   "a*b",
			want: Pattern{Raw: "a*b", NameGlobs: []string{"a*b"}},
		},
	}
	for _, c := range cases {
		got, err := parsePattern(c.in)
		if err != nil {
			t.Fatalf("parsePattern(%q): %v", c.in, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("parsePattern(%q)\n got %+v\nwant %+v", c.in, got, c.want)
		}
	}
}

func TestParsePatternErrors(t *testing.T) {
	for _, in := range []string{"", "   ", `"season 3`} {
		if _, err := parsePattern(in); err == nil {
			t.Errorf("parsePattern(%q) should fail", in)
		}
	}
}

func TestFTSQueryQuotesTerms(t *testing.T) {
	// "3" is too short for the trigram index, so it becomes a LIKE filter
	// instead of an index term.
	p, err := parsePattern("season 3")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.FTSQuery(), `"season"`; got != want {
		t.Errorf("FTSQuery = %q, want %q", got, want)
	}
	if got, want := p.Likes, []string{"3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Likes = %v, want %v", got, want)
	}

	// Double quotes inside a term must be doubled for FTS5.
	p = Pattern{FTSTerms: []string{`say "hi"`, "season"}}
	if got, want := p.FTSQuery(), `"say ""hi""" AND "season"`; got != want {
		t.Errorf("FTSQuery = %q, want %q", got, want)
	}
}

func TestLongestLiteral(t *testing.T) {
	cases := map[string]string{
		"*.mkv":        ".mkv",
		"a*bcdef*gh":   "bcdef",
		"no-glob-here": "no-glob-here",
		"[abc]":        "",
		"[abc]xyz":     "xyz",
		"ab[cd]ef":     "ab",
	}
	for in, want := range cases {
		if got := longestLiteral(in); got != want {
			t.Errorf("longestLiteral(%q) = %q, want %q", in, got, want)
		}
	}
}
