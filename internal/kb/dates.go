package kb

import (
	"fmt"
	"time"
)

// AnnualDate is a month/day that recurs every year, with an optional year (e.g. birth year).
type AnnualDate struct {
	Year  int // 0 when unknown
	Month time.Month
	Day   int
}

func ParseAnnualDate(s string) (AnnualDate, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return AnnualDate{Year: t.Year(), Month: t.Month(), Day: t.Day()}, nil
	}
	t, err := time.Parse("01-02", s)
	if err != nil {
		if s == "02-29" {
			return AnnualDate{Month: time.February, Day: 29}, nil
		}
		return AnnualDate{}, fmt.Errorf("%q is not MM-DD or YYYY-MM-DD", s)
	}
	return AnnualDate{Month: t.Month(), Day: t.Day()}, nil
}

func (d AnnualDate) String() string {
	if d.Year != 0 {
		return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
	}
	return fmt.Sprintf("%02d-%02d", d.Month, d.Day)
}

// in returns the occurrence in the given year; Feb 29 falls back to Feb 28 in non-leap years.
func (d AnnualDate) in(year int, loc *time.Location) time.Time {
	day := d.Day
	if d.Month == time.February && day == 29 && !isLeap(year) {
		day = 28
	}
	return time.Date(year, d.Month, day, 0, 0, 0, 0, loc)
}

// Next returns the first occurrence on or after the calendar day of now.
func (d AnnualDate) Next(now time.Time) time.Time {
	today := startOfDay(now)
	if t := d.in(today.Year(), now.Location()); !t.Before(today) {
		return t
	}
	return d.in(today.Year()+1, now.Location())
}

// DaysUntil counts calendar days until the next occurrence (0 = today).
func (d AnnualDate) DaysUntil(now time.Time) int {
	return daysBetween(startOfDay(now), d.Next(now))
}

// AgeAtNext returns the age reached at the next occurrence, or 0 when the year is unknown.
func (d AnnualDate) AgeAtNext(now time.Time) int {
	if d.Year == 0 {
		return 0
	}
	return d.Next(now).Year() - d.Year
}

func ParseDate(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not YYYY-MM-DD", s)
	}
	return t, nil
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func daysBetween(a, b time.Time) int {
	ua := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	ub := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(ub.Sub(ua).Hours() / 24)
}

func isLeap(y int) bool {
	return y%4 == 0 && (y%100 != 0 || y%400 == 0)
}
