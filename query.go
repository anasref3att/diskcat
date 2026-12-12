// query.go turns what a person types into a plan the store can run:
// "<disk>:<path>" references and search patterns that mix substrings and
// globs. Nothing here touches the database, which is why it is easy to test.
package main

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PathRef is a location inside the catalog: a disk reference plus a path
// relative to that disk's root.
type PathRef struct {
	Disk string
	Path string
}

// ParsePathRef parses "3:/Movies", "3:" and "WD 4TB #3:/Movies/2024".
// The first colon separates the disk from the path; labels cannot contain one.
func parsePathRef(s string) (PathRef, error) {
	i := strings.Index(s, ":")
	if i < 0 {
		return PathRef{}, fmt.Errorf("expected <disk>:<path>, got %q (for example 3:/Movies)", s)
	}
	disk := strings.TrimSpace(s[:i])
	if disk == "" {
		return PathRef{}, fmt.Errorf("%q has no disk before the colon (for example 3:/Movies)", s)
	}
	rest := strings.ReplaceAll(s[i+1:], "\\", "/")
	if !strings.HasPrefix(rest, "/") {
		rest = "/" + rest
	}
	return PathRef{Disk: disk, Path: path.Clean(rest)}, nil
}

// JoinRoot maps a catalog-relative path onto the disk root that was scanned.
func joinRoot(root, rel string) string {
	root = strings.TrimSuffix(strings.ReplaceAll(root, "\\", "/"), "/")
	if rel == "" || rel == "/" {
		return root
	}
	return root + rel
}

// Plan is what a pattern needs from the database.
type Pattern struct {
	// FTSTerms are substrings at least three characters long. They narrow the
	// scan with the trigram index; the globs and likes below still decide.
	FTSTerms []string
	// NameGlobs apply to the file name only.
	NameGlobs []string
	// PathGlobs apply to the whole path.
	PathGlobs []string
	// Likes are substrings too short for the trigram index.
	Likes []string
	// Raw is the pattern the person typed, for echoing back.
	Raw string
}

// HasFilters reports whether the plan constrains anything.
func (p Pattern) HasFilters() bool {
	return len(p.FTSTerms) > 0 || len(p.NameGlobs) > 0 || len(p.PathGlobs) > 0 || len(p.Likes) > 0
}

const globChars = `*?[`

func hasGlob(s string) bool { return strings.ContainsAny(s, globChars) }

// ParsePattern splits a pattern on spaces (quotes group words), then works out
// how each term is best matched. Terms are ANDed.
func parsePattern(pattern string) (Pattern, error) {
	p := Pattern{Raw: pattern}
	tokens, err := split(pattern)
	if err != nil {
		return p, err
	}
	if len(tokens) == 0 {
		return p, fmt.Errorf("empty search pattern")
	}
	for _, tok := range tokens {
		if hasGlob(tok) {
			if strings.Contains(tok, "/") {
				p.PathGlobs = append(p.PathGlobs, tok)
			} else {
				p.NameGlobs = append(p.NameGlobs, tok)
			}
			if lit := longestLiteral(tok); utf8.RuneCountInString(lit) >= 3 {
				p.FTSTerms = append(p.FTSTerms, lit)
			}
			continue
		}
		if utf8.RuneCountInString(tok) >= 3 {
			p.FTSTerms = append(p.FTSTerms, tok)
		} else {
			p.Likes = append(p.Likes, tok)
		}
	}
	return p, nil
}

// split cuts a pattern into terms, keeping "quoted phrases" together.
func split(s string) ([]string, error) {
	var out []string
	var b strings.Builder
	inQuote, started := false, false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
			started = true
		case unicode.IsSpace(r) && !inQuote:
			if started {
				out = append(out, b.String())
				b.Reset()
				started = false
			}
		default:
			b.WriteRune(r)
			started = true
		}
	}
	if inQuote {
		return nil, fmt.Errorf("unbalanced quote in pattern %q", s)
	}
	if started {
		out = append(out, b.String())
	}
	return out, nil
}

// longestLiteral returns the longest run of characters in s that must appear
// verbatim in any path the glob matches: the fragment the trigram index can
// look up. Characters inside a [character class] are alternatives, not
// literals, so they are dropped.
func longestLiteral(s string) string {
	best, cur := "", ""
	inClass := false
	keep := func() {
		if utf8.RuneCountInString(cur) > utf8.RuneCountInString(best) {
			best = cur
		}
		cur = ""
	}
	for _, r := range s {
		switch {
		case r == '[':
			inClass = true
			keep()
		case r == ']' && inClass:
			inClass = false
		case inClass:
			// part of a character class: an alternative, not a literal
		case strings.ContainsRune(globChars, r):
			keep()
		default:
			cur += string(r)
		}
	}
	keep()
	return best
}

// FTSQuery renders the plan's terms as an FTS5 expression: every term is a
// quoted phrase, ANDed together, which the trigram tokenizer matches as a
// substring.
func (p Pattern) FTSQuery() string {
	quoted := make([]string, 0, len(p.FTSTerms))
	for _, t := range p.FTSTerms {
		quoted = append(quoted, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
	}
	return strings.Join(quoted, " AND ")
}
