package store

import (
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const TrigramMinRunes = 3

// SnippetAround returns up to 40 runes on each side of the first match.
func SnippetAround(text, query string) string {
	runes := []rune(text)
	idx := max(strings.Index(text, query), 0)
	start := utf8.RuneCountInString(text[:idx])
	from, to := max(start-40, 0), min(start+utf8.RuneCountInString(query)+40, len(runes))
	out := string(runes[from:to])
	if from > 0 {
		out = "…" + out
	}
	if to < len(runes) {
		out += "…"
	}
	return out
}

func EscapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

// scanRows iterates rows, calls fn per row, closes rows and surfaces rows.Err.
func scanRows(rows *sql.Rows, fn func(scan func(...any) error) error) error {
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func FormatZeroableTimestamp(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return FormatTimestamp(value)
}

func ParseOptionalTime(value, field string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	return ParseTimestamp(value, field)
}

func UniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}
