package indexers

import (
	"regexp"
	"strconv"
	"strings"
)

// ParsedTitle is the result of parsing a release title such as
// "Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)".
type ParsedTitle struct {
	Author string
	Title  string
	Series string
	Num    string
	Format string
	Year   int
}

var (
	fmtTagRe          = regexp.MustCompile(`(?i)[\[\(]\s*(epub|pdf|mobi|azw3|azw|fb2|cbz|cbr|lit|rtf|doc)\s*[\]\)]`)
	yearParenRe       = regexp.MustCompile(`\(\s*((?:19|20)\d{2})\s*\)`)
	seriesRe          = regexp.MustCompile(`(?i)\(([^()]*?)(?:\s*(?:#|book\s+|vol\.?\s*|volume\s+)\s*(\d+(?:\.\d+)?))\s*\)`)
	plainNumRe        = regexp.MustCompile(`(?i)\(#\s*(\d+(?:\.\d+)?)\)`)
	extDotRe          = regexp.MustCompile(`(?i)\.(epub|pdf|mobi|azw3|azw|fb2|cbz|cbr)\b`)
	bracketTagRe      = regexp.MustCompile(`\[[^\]]*\]`)
	bracketParenTagRe = regexp.MustCompile(`\((?:Retail|eBook|EPUB|PDF|MOBI|AZW3|AZW|True|HQ|Scan|Fixed|RETAIL)\)`)
	authorDashRe      = regexp.MustCompile(`\s+-\s+`)
	spaceRe           = regexp.MustCompile(`\s+`)
)

// ParseBookTitle extracts author, title, series, volume, format and year from
// a scene-style release title. It is deliberately lenient: any component that
// cannot be identified is left empty.
func ParseBookTitle(s string) ParsedTitle {
	orig := strings.TrimSpace(s)
	out := ParsedTitle{}
	if orig == "" {
		return out
	}
	work := orig

	// Extension from a filename-like title.
	if m := extDotRe.FindStringSubmatch(work); m != nil {
		out.Format = strings.ToLower(m[1])
	}

	// Year: prefer the trailing "(YYYY)".
	if locs := yearParenRe.FindAllStringSubmatchIndex(work, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		out.Year, _ = strconv.Atoi(work[last[2]:last[3]])
		work = strings.TrimSpace(work[:last[0]] + " " + work[last[1]:])
	}

	// Format tags like [EPUB] or (PDF).
	if m := fmtTagRe.FindStringSubmatch(work); m != nil {
		if out.Format == "" {
			out.Format = strings.ToLower(m[1])
		}
		work = strings.TrimSpace(fmtTagRe.ReplaceAllString(work, " "))
	}

	// Author - Title split.
	author := ""
	titlePart := work
	if parts := authorDashRe.Split(work, 2); len(parts) == 2 && strings.TrimSpace(parts[0]) != "" && len(parts[0]) <= 60 {
		author = strings.TrimSpace(parts[0])
		titlePart = strings.TrimSpace(parts[1])
	}

	// Series / volume parenthetical: "(Series #3)", "(Series Book 3)", "(#3)".
	if m := seriesRe.FindStringSubmatch(titlePart); m != nil {
		out.Series = strings.TrimSpace(m[1])
		out.Num = strings.TrimSpace(m[2])
		titlePart = strings.TrimSpace(seriesRe.ReplaceAllString(titlePart, " "))
	} else if m := plainNumRe.FindStringSubmatch(titlePart); m != nil {
		out.Num = strings.TrimSpace(m[1])
		titlePart = strings.TrimSpace(plainNumRe.ReplaceAllString(titlePart, " "))
	}

	// Clean residual bracket/paren tags and whitespace.
	titlePart = bracketTagRe.ReplaceAllString(titlePart, " ")
	titlePart = bracketParenTagRe.ReplaceAllString(titlePart, " ")
	titlePart = strings.TrimSpace(spaceRe.ReplaceAllString(titlePart, " "))
	titlePart = strings.Trim(titlePart, " .-_")

	// Filename-style extension suffix: strip from the title.
	if loc := extDotRe.FindStringSubmatchIndex(titlePart); loc != nil {
		if out.Format == "" {
			out.Format = strings.ToLower(titlePart[loc[2]:loc[3]])
		}
		titlePart = strings.TrimSpace(titlePart[:loc[0]] + " " + titlePart[loc[1]:])
		titlePart = strings.Trim(titlePart, " .-_")
	}

	out.Author = author
	out.Title = titlePart
	if out.Title == "" {
		out.Title = orig
	}
	return out
}

// StripBracketTags removes [..] tags (for token scoring).
func StripBracketTags(s string) string {
	return strings.TrimSpace(bracketTagRe.ReplaceAllString(s, " "))
}
