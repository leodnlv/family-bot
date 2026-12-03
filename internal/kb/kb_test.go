package kb

import (
	"strings"
	"testing"
	"time"
)

var ams, _ = time.LoadLocation("Europe/Amsterdam")

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, ams)
	if err != nil {
		panic(err)
	}
	return t
}

func TestAnnualDateNext(t *testing.T) {
	cases := []struct {
		date, now string
		days, age int
	}{
		{"1990-03-14", "2026-03-14 23:30", 0, 36},
		{"1990-03-14", "2026-03-15 00:10", 364, 37},
		{"12-31", "2026-12-03 10:00", 28, 0},
		{"02-29", "2027-02-27 10:00", 1, 0},        // non-leap year falls back to Feb 28
		{"2000-02-29", "2028-02-01 10:00", 28, 28}, // leap year keeps Feb 29
		{"03-30", "2026-03-28 12:00", 2, 0},        // across the DST switch (Mar 29)
	}
	for _, c := range cases {
		d, err := ParseAnnualDate(c.date)
		if err != nil {
			t.Fatal(err)
		}
		now := at(c.now)
		if got := d.DaysUntil(now); got != c.days {
			t.Errorf("%s at %s: days = %d, want %d", c.date, c.now, got, c.days)
		}
		if got := d.AgeAtNext(now); got != c.age {
			t.Errorf("%s at %s: age = %d, want %d", c.date, c.now, got, c.age)
		}
	}
}

func birthdays() Template {
	return Template{
		Fields: []Field{
			{Name: "name", Type: TypeText, Required: true},
			{Name: "birthday", Type: TypeAnnualDate, Required: true},
			{Name: "relation", Type: TypeEnum, Options: []string{"family", "friend"}},
			{Name: "gift_ideas", Type: TypeList},
		},
		Summary: Summary{
			Sort: "next:birthday",
			Line: "{{.name}} — {{date .birthday}}{{if age .birthday}} (turns {{age .birthday}}){{end}} · in {{days .birthday}}d",
		},
		Reminders: []ReminderRule{{Field: "birthday", DaysBefore: []int{3, 0}, Text: "🎂 {{.name}}"}},
	}
}

func TestTemplateValidate(t *testing.T) {
	if err := birthdays().Validate(); err != nil {
		t.Fatalf("valid template rejected: %v", err)
	}

	bad := map[string]func(*Template){
		"no fields":        func(t *Template) { t.Fields = nil },
		"bad name":         func(t *Template) { t.Fields[0].Name = "Full Name" },
		"bad type":         func(t *Template) { t.Fields[0].Type = "string" },
		"enum w/o options": func(t *Template) { t.Fields[2].Options = nil },
		"sort unknown":     func(t *Template) { t.Summary.Sort = "age" },
		"next on text":     func(t *Template) { t.Summary.Sort = "next:name" },
		"broken line":      func(t *Template) { t.Summary.Line = "{{.name" },
		"unknown func":     func(t *Template) { t.Summary.Line = "{{upper .name}}" },
		"reminder field":   func(t *Template) { t.Reminders[0].Field = "name" },
		"reminder at":      func(t *Template) { t.Reminders[0].At = "9am" },
	}
	for name, mutate := range bad {
		tmpl := birthdays()
		tmpl.Fields = append([]Field(nil), tmpl.Fields...)
		tmpl.Reminders = append([]ReminderRule(nil), tmpl.Reminders...)
		mutate(&tmpl)
		if err := tmpl.Validate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestNormalize(t *testing.T) {
	tmpl := birthdays()

	got, err := tmpl.Normalize(nil, map[string]any{
		"name": " Bob ", "birthday": "03-14", "relation": "Friend", "gift_ideas": []any{"whiskey", " "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["name"] != "Bob" || got["birthday"] != "03-14" || got["relation"] != "friend" || len(got["gift_ideas"].([]any)) != 1 {
		t.Fatalf("normalized: %#v", got)
	}

	patched, err := tmpl.Normalize(got, map[string]any{"birthday": "1990-03-15", "relation": nil})
	if err != nil {
		t.Fatal(err)
	}
	if patched["birthday"] != "1990-03-15" || patched["relation"] != nil || patched["name"] != "Bob" {
		t.Fatalf("patched: %#v", patched)
	}

	for name, data := range map[string]map[string]any{
		"missing required": {"name": "Bob"},
		"unknown field":    {"name": "Bob", "birthday": "03-14", "age": 3},
		"bad date":         {"name": "Bob", "birthday": "March 14"},
		"bad enum":         {"name": "Bob", "birthday": "03-14", "relation": "boss"},
	} {
		if _, err := tmpl.Normalize(nil, data); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestRenderSummary(t *testing.T) {
	tmpl := birthdays()
	now := at("2026-12-03 10:00")
	entries := []Entry{
		{ID: 1, Data: map[string]any{"name": "Bob <3", "birthday": "1990-03-14"}},
		{ID: 2, Data: map[string]any{"name": "Alice", "birthday": "12-05"}},
	}
	out := RenderSummary("🎂 Birthdays", tmpl, entries, now)

	lines := strings.Split(out, "\n")
	if lines[0] != "<b>🎂 Birthdays</b> · 2 entries" {
		t.Fatalf("header: %q", lines[0])
	}
	if lines[2] != "• Alice — Dec 5 · in 2d" {
		t.Fatalf("first entry should be the soonest: %q", lines[2])
	}
	if lines[3] != "• Bob &lt;3 — Mar 14 (turns 37) · in 101d" {
		t.Fatalf("second entry: %q", lines[3])
	}

	empty := RenderSummary("X", tmpl, nil, now)
	if !strings.Contains(empty, "0 entries") {
		t.Fatalf("empty: %q", empty)
	}
}

func TestDefaultLine(t *testing.T) {
	tmpl := Template{Fields: []Field{{Name: "item", Type: TypeText}, {Name: "qty", Type: TypeNumber}, {Name: "done", Type: TypeBool}}}
	got := tmpl.defaultLine(map[string]any{"item": "milk & eggs", "qty": 2.0, "done": false})
	if got != "<b>milk &amp; eggs</b> · 2 · no" {
		t.Fatalf("default line: %q", got)
	}
}
