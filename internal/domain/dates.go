package domain

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

var ErrInvalid = errors.New("invalid input")

// Month is a civil calendar month in YYYY-MM form.
type Month string

func (m Month) Valid() bool {
	s := string(m)
	if len(s) != 7 || s[4] != '-' {
		return false
	}
	for _, i := range []int{0, 1, 2, 3, 5, 6} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	y, _ := strconv.Atoi(s[:4])
	n, _ := strconv.Atoi(s[5:])
	return y >= 1900 && n >= 1 && n <= 12
}

type Period struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func civilDate(s string) (time.Time, error) {
	if len(s) != 10 {
		return time.Time{}, ErrInvalid
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s {
		return time.Time{}, ErrInvalid
	}
	return t, nil
}

func (p Period) days() (time.Time, int, error) {
	from, err := civilDate(p.From)
	if err != nil {
		return time.Time{}, 0, ErrInvalid
	}
	to, err := civilDate(p.To)
	if err != nil || to.Before(from) {
		return time.Time{}, 0, ErrInvalid
	}
	// Sub can saturate for dates far apart, so bound the interval first.
	if to.After(from.AddDate(0, 0, 365)) {
		return time.Time{}, 0, ErrInvalid
	}
	return from, int(to.Sub(from)/(24*time.Hour)) + 1, nil
}

func (p Period) Valid() bool { _, _, err := p.days(); return err == nil }

func MonthPeriod(m Month) (Period, error) {
	if !m.Valid() {
		return Period{}, ErrInvalid
	}
	y, _ := strconv.Atoi(string(m)[:4])
	n, _ := strconv.Atoi(string(m)[5:])
	last := time.Date(y, time.Month(n)+1, 0, 0, 0, 0, 0, time.UTC)
	return Period{From: fmt.Sprintf("%s-01", m), To: last.Format("2006-01-02")}, nil
}

type Block struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount int64  `json:"amount"`
}

// Blocks distributes residual cents to the earliest blocks, including deficits.
func Blocks(p Period, balance int64) ([]Block, error) {
	start, days, err := p.days()
	if err != nil {
		return nil, err
	}
	n := (days + 6) / 7
	base, remainder := balance/int64(n), balance%int64(n)
	blocks := make([]Block, n)
	for i := range blocks {
		last := i*7 + 6
		if last >= days {
			last = days - 1
		}
		amount := base
		if remainder > 0 && int64(i) < remainder {
			amount++
		}
		if remainder < 0 && int64(i) < -remainder {
			amount--
		}
		blocks[i] = Block{start.AddDate(0, 0, i*7).Format("2006-01-02"), start.AddDate(0, 0, last).Format("2006-01-02"), amount}
	}
	return blocks, nil
}
