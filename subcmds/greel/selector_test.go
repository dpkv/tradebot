// Copyright (c) 2026 Deepak Vankadaru

package greel

import (
	"strings"
	"testing"
	"time"

	"github.com/bvk/tradebot/gobs"
	"github.com/bvk/tradebot/optpos"
	"github.com/shopspring/decimal"
)

func TestPrintSelection(t *testing.T) {
	dec := decimal.RequireFromString
	now := time.Date(2026, 11, 2, 15, 0, 0, 0, time.UTC)
	near := now.Add(30 * 24 * time.Hour)
	contract := func(id, typ, strike, bid, ask string) *gobs.OptionContract {
		return &gobs.OptionContract{
			ContractID: id, Underlying: "SOXL", OptionType: typ, Strike: dec(strike), Delta: dec("-0.25"),
			Theta: dec("-0.042"), ImpliedVolatility: dec("1.85"),
			Expiry: near, ContractSize: dec("100"), Bid: dec(bid), Ask: dec(ask), OpenInterest: dec("500"),
		}
	}
	x := &optpos.Explanation{
		Now: now,
		Rejected: []*optpos.Rejection{
			{Contract: contract("C50", "CALL", "50", "1", "1.1"), Reason: optpos.RejectOptionType, Detail: "CALL, want PUT"},
			{Contract: contract("P45", "PUT", "45", "1", "1.1"), Reason: optpos.RejectMaxStrike, Detail: "45 > 40"},
			{Contract: contract("P35", "PUT", "35", "0.10", "0.11"), Reason: optpos.RejectPremium, Detail: "mid 0.105 < 0.12"},
		},
		Candidates: []*optpos.Selection{
			{Contract: contract("P40", "PUT", "40", "0.90", "1.00"), MinPremium: dec("0.14")},
			{Contract: contract("P39", "PUT", "39", "0.80", "0.90"), MinPremium: dec("0.13")},
		},
	}
	c := &optpos.Constraint{Underlying: "SOXL", OptionType: "PUT", MaxStrike: dec("40"), ContractSize: dec("100")}
	k := &gobs.WheelKnobs{MinDTE: 7, MaxDTE: 45, MinPremiumYield: dec("0.04"), MinOpenInterest: dec("100"), MaxSpreadPct: dec("20"), MaxAbsDelta: dec("0.3")}

	var b strings.Builder
	printSelection(&b, x, 5, c, k, []string{"P39"}, false)
	out := b.String()
	for _, want := range []string{
		"Constraint: SOXL PUT, strike <= 40, 100 shares per contract",
		"days to expiry 7 to 45, max abs delta 0.3, min premium yield 4% a year",
		"Delta",
		"-0.250",
		"Theta",
		"IV%",
		"-0.042",
		"185.0",
		"Chain: 5 contracts, 3 filtered out, 2 remain",
		"other option type    1",
		"premium below floor",
		"mid 0.105 < 0.12",
		"bought back",
		"Selected: P40, strike 40 expiring 2026-12-02, sold for at least 0.14 a share.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// Without --all, contracts failing the type or strike checks are only
	// counted.
	if strings.Contains(out, "45 > 40") {
		t.Errorf("output lists a strike rejection without --all:\n%s", out)
	}
	b.Reset()
	printSelection(&b, x, 5, c, k, nil, true)
	if !strings.Contains(b.String(), "45 > 40") {
		t.Errorf("--all output lacks the strike rejection:\n%s", b.String())
	}
}
