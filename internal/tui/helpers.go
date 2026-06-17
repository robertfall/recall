package tui

import (
	"database/sql"
	"html"
	"strings"
)

func nullString(value sql.NullString, fallback string) string {
	if value.Valid && value.String != "" {
		return value.String
	}
	return fallback
}

func oneLine(value string, limit int) string {
	text := strings.Join(strings.Fields(value), " ")
	text = html.UnescapeString(text)
	if len(text) <= limit {
		return text
	}
	return strings.TrimSpace(text[:limit-1]) + "..."
}

func cleanSnippet(value string) string {
	value = strings.ReplaceAll(value, "[", "")
	value = strings.ReplaceAll(value, "]", "")
	return html.UnescapeString(value)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func indent(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = prefix + line
	}
	return strings.Join(lines, "\n")
}
