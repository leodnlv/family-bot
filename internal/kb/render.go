package kb

import (
	"fmt"
	"html"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
)

type Entry struct {
	ID   int64
	Data map[string]any
}

// lineFuncs are available in summary lines and reminder texts.
func lineFuncs(now time.Time) template.FuncMap {
	return template.FuncMap{
		// date formats a date or annual_date value as "Mar 14".
		"date": func(v any) string {
			s, _ := v.(string)
			if d, err := ParseAnnualDate(s); err == nil {
				return time.Date(2000, d.Month, d.Day, 0, 0, 0, 0, time.UTC).Format("Jan 2")
			}
			return s
		},
		// days returns calendar days until the next occurrence of an annual_date (or until a date).
		"days": func(v any) int {
			s, _ := v.(string)
			if d, err := ParseAnnualDate(s); err == nil {
				return d.DaysUntil(now)
			}
			return 0
		},
		// age returns the age reached at the next occurrence of an annual_date with a known year.
		"age": func(v any) int {
			s, _ := v.(string)
			if d, err := ParseAnnualDate(s); err == nil {
				return d.AgeAtNext(now)
			}
			return 0
		},
		// when describes the next occurrence relative to today: "today", "tomorrow", "in 3 days".
		"when": func(v any) string {
			s, _ := v.(string)
			d, err := ParseAnnualDate(s)
			if err != nil {
				return ""
			}
			return Relative(d.DaysUntil(now))
		},
		"join": func(v any) string {
			items, _ := v.([]any)
			parts := make([]string, len(items))
			for i, it := range items {
				parts[i] = fmt.Sprint(it)
			}
			return strings.Join(parts, ", ")
		},
	}
}

// renderLine renders one entry with the summary line template. Values are HTML-escaped first.
func (t Template) renderLine(data map[string]any, now time.Time) (string, error) {
	if t.Summary.Line == "" {
		return t.defaultLine(data), nil
	}
	tmpl, err := template.New("line").Funcs(lineFuncs(now)).Option("missingkey=zero").Parse(t.Summary.Line)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, escapedView(t, data)); err != nil {
		return "", err
	}
	return b.String(), nil
}

// RenderText renders an arbitrary template (e.g. reminder text) against an entry.
func (t Template) RenderText(text string, data map[string]any, now time.Time) (string, error) {
	tmpl, err := template.New("text").Funcs(lineFuncs(now)).Option("missingkey=zero").Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, escapedView(t, data)); err != nil {
		return "", err
	}
	return b.String(), nil
}

// escapedView fills every template field (so missing ones render empty) and escapes strings for HTML.
func escapedView(t Template, data map[string]any) map[string]any {
	view := map[string]any{}
	for _, f := range t.Fields {
		view[f.Name] = ""
	}
	for k, v := range data {
		switch s := v.(type) {
		case string:
			view[k] = html.EscapeString(s)
		case []any:
			items := make([]any, len(s))
			for i, it := range s {
				items[i] = html.EscapeString(fmt.Sprint(it))
			}
			view[k] = items
		default:
			view[k] = v
		}
	}
	return view
}

func (t Template) defaultLine(data map[string]any) string {
	var parts []string
	for _, f := range t.Fields {
		v, ok := data[f.Name]
		if !ok {
			continue
		}
		s := formatValue(v)
		if f.Type == TypeAnnualDate {
			if d, err := ParseAnnualDate(s); err == nil {
				s = time.Date(2000, d.Month, d.Day, 0, 0, 0, 0, time.UTC).Format("Jan 2")
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "<b>"+html.EscapeString(s)+"</b>")
		} else {
			parts = append(parts, html.EscapeString(s))
		}
	}
	return strings.Join(parts, " · ")
}

func formatValue(v any) string {
	switch x := v.(type) {
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []any:
		parts := make([]string, len(x))
		for i, it := range x {
			parts[i] = fmt.Sprint(it)
		}
		return strings.Join(parts, ", ")
	default:
		return fmt.Sprint(v)
	}
}

// Sort orders entries per summary.sort; entries missing the sort field go last.
func (t Template) Sort(entries []Entry, now time.Time) {
	spec := t.Summary.Sort
	if spec == "" {
		return
	}
	desc := strings.HasPrefix(spec, "-")
	next := strings.HasPrefix(spec, "next:")
	field := strings.TrimPrefix(strings.TrimPrefix(spec, "-"), "next:")

	key := func(e Entry) (float64, string, bool) {
		v, ok := e.Data[field]
		if !ok {
			return 0, "", false
		}
		if next {
			s, _ := v.(string)
			if d, err := ParseAnnualDate(s); err == nil {
				f, _ := t.Field(field)
				if f.Type == TypeAnnualDate {
					return float64(d.DaysUntil(now)), "", true
				}
				if dt, err := ParseDate(s); err == nil {
					return float64(daysBetween(startOfDay(now), dt)), "", true
				}
			}
			return 0, "", false
		}
		if n, ok := v.(float64); ok {
			return n, "", true
		}
		return 0, strings.ToLower(formatValue(v)), true
	}

	sort.SliceStable(entries, func(i, j int) bool {
		ni, si, oki := key(entries[i])
		nj, sj, okj := key(entries[j])
		if oki != okj {
			return oki
		}
		less := ni < nj || (ni == nj && si < sj)
		if desc {
			less = ni > nj || (ni == nj && si > sj)
		}
		return less
	})
}

const maxSummaryLen = 3900

// RenderSummary renders the pinned summary message for a directory.
func RenderSummary(title string, t Template, entries []Entry, now time.Time) string {
	sorted := slices.Clone(entries)
	t.Sort(sorted, now)

	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b> · %d %s\n", html.EscapeString(title), len(sorted), plural(len(sorted), "entry", "entries"))
	if len(sorted) == 0 {
		b.WriteString("\n<i>Empty for now. Just tell me what to add.</i>")
		return b.String()
	}
	b.WriteString("\n")
	for i, e := range sorted {
		line, err := t.renderLine(e.Data, now)
		if err != nil {
			line = t.defaultLine(e.Data)
		}
		line = "• " + line + "\n"
		if b.Len()+len(line) > maxSummaryLen {
			fmt.Fprintf(&b, "<i>…and %d more</i>", len(sorted)-i)
			break
		}
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

// DescribeTemplate renders a human-readable template preview for confirmation messages.
func DescribeTemplate(t Template) string {
	var b strings.Builder
	for _, f := range t.Fields {
		fmt.Fprintf(&b, "• <b>%s</b> — %s", html.EscapeString(f.Name), f.Type)
		if f.Type == TypeEnum {
			fmt.Fprintf(&b, " (%s)", html.EscapeString(strings.Join(f.Options, ", ")))
		}
		if f.Required {
			b.WriteString(", required")
		}
		if f.Description != "" {
			fmt.Fprintf(&b, " — <i>%s</i>", html.EscapeString(f.Description))
		}
		b.WriteString("\n")
	}
	for _, r := range t.Reminders {
		days := make([]string, len(r.DaysBefore))
		for i, d := range r.DaysBefore {
			if d == 0 {
				days[i] = "on the day"
			} else {
				days[i] = fmt.Sprintf("%d %s before", d, plural(d, "day", "days"))
			}
		}
		at := r.At
		if at == "" {
			at = DefaultReminderTime
		}
		fmt.Fprintf(&b, "⏰ Reminder on <b>%s</b>: %s at %s\n", html.EscapeString(r.Field), strings.Join(days, ", "), at)
	}
	return strings.TrimRight(b.String(), "\n")
}

const DefaultReminderTime = "09:00"

func Relative(days int) string {
	switch days {
	case 0:
		return "today"
	case 1:
		return "tomorrow"
	default:
		return fmt.Sprintf("in %d days", days)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
