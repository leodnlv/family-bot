package kb

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"
)

type FieldType string

const (
	TypeText       FieldType = "text"
	TypeNumber     FieldType = "number"
	TypeBool       FieldType = "bool"
	TypeDate       FieldType = "date"
	TypeAnnualDate FieldType = "annual_date"
	TypeEnum       FieldType = "enum"
	TypeList       FieldType = "list"
)

var fieldTypes = []FieldType{TypeText, TypeNumber, TypeBool, TypeDate, TypeAnnualDate, TypeEnum, TypeList}

type Field struct {
	Name        string    `json:"name" jsonschema:"lowercase snake_case field name"`
	Type        FieldType `json:"type" jsonschema:"one of: text, number, bool, date (YYYY-MM-DD), annual_date (MM-DD or YYYY-MM-DD, recurs yearly, e.g. birthdays), enum, list (list of strings)"`
	Required    bool      `json:"required,omitempty"`
	Options     []string  `json:"options,omitempty" jsonschema:"allowed values, enum fields only"`
	Description string    `json:"description,omitempty" jsonschema:"short hint shown to the family"`
}

type Summary struct {
	Sort string `json:"sort,omitempty" jsonschema:"how the pinned summary is ordered: <field> ascending, -<field> descending, or next:<field> for upcoming-first on date/annual_date fields"`
	Line string `json:"line,omitempty" jsonschema:"Go text/template for one summary line, rendered as Telegram HTML. Fields are {{.field}}. Functions: date (Mar 14), days (days until next occurrence), when (today / tomorrow / in N days), age (age reached at next occurrence, 0 if birth year unknown), join (lists). Example: <b>{{.name}}</b> — {{date .birthday}}{{if age .birthday}} (turns {{age .birthday}}){{end}}. Omit for a default line."`
}

type ReminderRule struct {
	Field      string `json:"field" jsonschema:"date or annual_date field to remind about"`
	DaysBefore []int  `json:"days_before" jsonschema:"days before the date to remind; 0 = on the day"`
	At         string `json:"at,omitempty" jsonschema:"local time HH:MM, default 09:00"`
	Text       string `json:"text" jsonschema:"reminder message template, same syntax and functions as summary.line"`
}

type Template struct {
	Fields    []Field        `json:"fields"`
	Summary   Summary        `json:"summary,omitempty" jsonschema:"how the pinned summary message in the directory topic looks"`
	Reminders []ReminderRule `json:"reminders,omitempty" jsonschema:"automatic reminders posted in the directory topic"`
}

var (
	fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	slugRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	clockRe     = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
)

func ValidSlug(s string) bool { return slugRe.MatchString(s) }

func (t Template) Field(name string) (Field, bool) {
	for _, f := range t.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

func (t Template) Validate() error {
	if len(t.Fields) == 0 {
		return errors.New("template needs at least one field")
	}
	seen := map[string]bool{}
	for _, f := range t.Fields {
		if !fieldNameRe.MatchString(f.Name) {
			return fmt.Errorf("field name %q must be lowercase snake_case", f.Name)
		}
		if seen[f.Name] {
			return fmt.Errorf("duplicate field %q", f.Name)
		}
		seen[f.Name] = true
		if !slices.Contains(fieldTypes, f.Type) {
			return fmt.Errorf("field %q: unknown type %q (use one of %v)", f.Name, f.Type, fieldTypes)
		}
		if f.Type == TypeEnum && len(f.Options) == 0 {
			return fmt.Errorf("enum field %q needs options", f.Name)
		}
	}

	if s := t.Summary.Sort; s != "" {
		name := strings.TrimPrefix(strings.TrimPrefix(s, "-"), "next:")
		f, ok := t.Field(name)
		if !ok {
			return fmt.Errorf("summary.sort refers to unknown field %q", name)
		}
		if strings.HasPrefix(s, "next:") && f.Type != TypeAnnualDate && f.Type != TypeDate {
			return fmt.Errorf("summary.sort next: needs a date or annual_date field, %q is %s", name, f.Type)
		}
	}
	if t.Summary.Line != "" {
		if _, err := t.renderLine(sampleEntry(t), time.Now()); err != nil {
			return fmt.Errorf("summary.line: %w", err)
		}
	}

	for i, r := range t.Reminders {
		f, ok := t.Field(r.Field)
		if !ok || (f.Type != TypeAnnualDate && f.Type != TypeDate) {
			return fmt.Errorf("reminders[%d].field must be a date or annual_date field", i)
		}
		if len(r.DaysBefore) == 0 {
			return fmt.Errorf("reminders[%d].days_before must list at least one day offset (0 = on the day)", i)
		}
		for _, d := range r.DaysBefore {
			if d < 0 || d > 365 {
				return fmt.Errorf("reminders[%d].days_before values must be 0..365", i)
			}
		}
		if r.At != "" && !clockRe.MatchString(r.At) {
			return fmt.Errorf("reminders[%d].at must be HH:MM", i)
		}
		if _, err := template.New("").Funcs(lineFuncs(time.Now())).Parse(r.Text); err != nil || r.Text == "" {
			return fmt.Errorf("reminders[%d].text must be a valid template: %v", i, err)
		}
	}
	return nil
}

// Normalize validates entry data against the template and converts values to canonical form.
// When base is non-nil, data is a patch applied on top of base: a null value removes a field.
func (t Template) Normalize(base map[string]any, data map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for name, raw := range data {
		f, ok := t.Field(name)
		if !ok {
			return nil, fmt.Errorf("unknown field %q (fields: %s)", name, t.fieldList())
		}
		if raw == nil || raw == "" {
			delete(out, name)
			continue
		}
		v, err := coerce(f, raw)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", name, err)
		}
		out[name] = v
	}
	for _, f := range t.Fields {
		if _, ok := out[f.Name]; f.Required && !ok {
			return nil, fmt.Errorf("field %q is required", f.Name)
		}
	}
	return out, nil
}

func (t Template) fieldList() string {
	names := make([]string, len(t.Fields))
	for i, f := range t.Fields {
		names[i] = f.Name + ":" + string(f.Type)
	}
	return strings.Join(names, ", ")
}

func coerce(f Field, raw any) (any, error) {
	switch f.Type {
	case TypeText:
		return toString(raw), nil
	case TypeNumber:
		switch v := raw.(type) {
		case float64:
			return v, nil
		case string:
			n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not a number", v)
			}
			return n, nil
		}
	case TypeBool:
		switch v := raw.(type) {
		case bool:
			return v, nil
		case string:
			b, err := strconv.ParseBool(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("%q is not true/false", v)
			}
			return b, nil
		}
	case TypeDate:
		s := toString(raw)
		if _, err := ParseDate(s); err != nil {
			return nil, err
		}
		return s, nil
	case TypeAnnualDate:
		d, err := ParseAnnualDate(toString(raw))
		if err != nil {
			return nil, err
		}
		return d.String(), nil
	case TypeEnum:
		s := toString(raw)
		for _, o := range f.Options {
			if strings.EqualFold(o, s) {
				return o, nil
			}
		}
		return nil, fmt.Errorf("%q is not one of %v", s, f.Options)
	case TypeList:
		switch v := raw.(type) {
		case []any:
			items := make([]any, 0, len(v))
			for _, it := range v {
				if s := strings.TrimSpace(toString(it)); s != "" {
					items = append(items, s)
				}
			}
			return items, nil
		case string:
			return []any{v}, nil
		}
	}
	return nil, fmt.Errorf("unexpected value %v for type %s", raw, f.Type)
}

func toString(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func sampleEntry(t Template) map[string]any {
	data := map[string]any{}
	for _, f := range t.Fields {
		switch f.Type {
		case TypeNumber:
			data[f.Name] = 1.0
		case TypeBool:
			data[f.Name] = true
		case TypeDate:
			data[f.Name] = "2000-01-02"
		case TypeAnnualDate:
			data[f.Name] = "1990-03-14"
		case TypeEnum:
			data[f.Name] = f.Options[0]
		case TypeList:
			data[f.Name] = []any{"a", "b"}
		default:
			data[f.Name] = "sample"
		}
	}
	return data
}
