package main

// Tip screen on the reader. Per the create-checkout reference (developer.sumup.
// com/api/readers/create-checkout, fetched 2026-12-17) the checkout accepts
// tip_rates (exactly three distinct numbers, each 0.01..1 in 0.01 steps; SumUp
// sorts them) and tip_timeout (integer seconds 30..120, default 30, valid only
// with tip_rates; Solo needs firmware 3.3.38.0+ [unverified: older firmware answers a
// 4xx we do not parse]). The shop sets them in plain percents:
// `sumup_tip_percents` = "10,15,20" and `sumup_tip_timeout`. Blank = no tip
// screen (today's behaviour). An invalid value turns the tip screen OFF with a
// log line and never blocks a sale.

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

type tipRatesState int

const (
	tipRatesOff tipRatesState = iota
	tipRatesOK
	tipRatesInvalid
)

func parseTipRates(s string) ([]float64, tipRatesState) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, tipRatesOff
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' })
	if len(parts) != 3 {
		return nil, tipRatesInvalid
	}
	pcts := make([]int, 0, 3)
	seen := map[int]bool{}
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 1 || n > 100 || seen[n] {
			return nil, tipRatesInvalid
		}
		seen[n] = true
		pcts = append(pcts, n)
	}
	sort.Ints(pcts)
	rates := make([]float64, 3)
	for i, n := range pcts {
		rates[i] = math.Round(float64(n)) / 100
	}
	return rates, tipRatesOK
}

// parseTipTimeout clamps to SumUp's 30..120; anything unreadable is the default.
func parseTipTimeout(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 30 {
		return 30
	}
	if n > 120 {
		return 120
	}
	return n
}
