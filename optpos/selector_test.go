// Copyright (c) 2026 Deepak Vankadaru

package optpos

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bvk/tradebot/gobs"
)

func TestKnobSelector(t *testing.T) {
	now := time.Date(2026, 11, 2, 15, 0, 0, 0, time.UTC)
	near := now.Add(30 * 24 * time.Hour)
	far := now.Add(60 * 24 * time.Hour)
	contract := func(id, typ, strike string, expiry time.Time, bid, ask, oi string) *gobs.OptionContract {
		return &gobs.OptionContract{
			ContractID: id, Underlying: "AAPL", OptionType: typ, Strike: d(strike),
			Expiry: expiry, ContractSize: d("100"), Bid: d(bid), Ask: d(ask), OpenInterest: d(oi),
		}
	}
	chain := []*gobs.OptionContract{
		contract("P200-near", "PUT", "200", near, "2.00", "2.20", "500"),
		contract("P190-near", "PUT", "190", near, "1.00", "1.10", "500"),
		contract("P190-far", "PUT", "190", far, "1.50", "1.60", "500"),
		contract("P195-wide", "PUT", "195", near, "1.00", "2.00", "500"),
		contract("P185-thin", "PUT", "185", near, "1.00", "1.10", "5"),
		contract("C220-near", "CALL", "220", near, "1.00", "1.10", "500"),
		contract("C230-near", "CALL", "230", near, "0.50", "0.55", "500"),
	}
	knobs := &gobs.WheelKnobs{MinDTE: 20, MaxDTE: 45, MinOpenInterest: d("100"), MaxSpreadPct: d("20"), MinPremiumYield: d("0.04")}
	sel, err := NewSelector("", knobs)
	if err != nil {
		t.Fatal(err)
	}
	sel.(*KnobSelector).now = func() time.Time { return now }
	ctx := context.Background()

	// P200 is above MaxStrike, P195 too wide, P190-far beyond MaxDTE.
	got, err := sel.Select(ctx, chain, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("195")})
	if err != nil {
		t.Fatal(err)
	}
	// 4% a year of 190 over 30 days: 190 × 0.04 × 30/365 = 0.6246…, rounded up.
	if got.Contract.ContractID != "P190-near" || !got.MinPremium.Equal(d("0.63")) {
		t.Errorf("put = %s min %s, want P190-near min 0.63", got.Contract.ContractID, got.MinPremium)
	}

	got, err = sel.Select(ctx, chain, &Constraint{Underlying: "AAPL", OptionType: "CALL", MinStrike: d("215")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Contract.ContractID != "C220-near" {
		t.Errorf("call = %s, want C220-near", got.Contract.ContractID)
	}

	// Excluded by a sibling; C230's mid 0.525 is below its 0.756 floor.
	_, err = sel.Select(ctx, chain, &Constraint{Underlying: "AAPL", OptionType: "CALL", MinStrike: d("215"),
		Exclude: func(id string) bool { return id == "C220-near" }})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("select with C220 excluded = %v, want os.ErrNotExist", err)
	}

	// Exclude claims every contract it doesn't exclude, so it is only asked
	// about contracts that pass every knob.
	var asked []string
	record := func(id string) bool {
		asked = append(asked, id)
		return false
	}
	if _, err := sel.Select(ctx, chain, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("195"), Exclude: record}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "P190-near" {
		t.Errorf("exclude asked about %v, want only P190-near", asked)
	}
	// P185-thin meets the constraint but not the open interest knob.
	asked = nil
	_, err = sel.Select(ctx, chain, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("185"), Exclude: record})
	if !errors.Is(err, os.ErrNotExist) || len(asked) != 0 {
		t.Errorf("select failing on knobs = %v and asked exclude about %v, want os.ErrNotExist and none", err, asked)
	}

	// The nearest expiry wins over a better strike further out.
	unbounded, err := NewSelector("", &gobs.WheelKnobs{MinDTE: 20, MinOpenInterest: d("100"), MaxSpreadPct: d("20"), MinPremiumYield: d("0.04")})
	if err != nil {
		t.Fatal(err)
	}
	unbounded.(*KnobSelector).now = func() time.Time { return now }
	got, err = unbounded.Select(ctx, []*gobs.OptionContract{
		contract("P195-far", "PUT", "195", far, "1.50", "1.60", "500"),
		contract("P190-near", "PUT", "190", near, "1.00", "1.10", "500"),
	}, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("200")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Contract.ContractID != "P190-near" {
		t.Errorf("put without a DTE bound = %s, want P190-near", got.Contract.ContractID)
	}

	// The floor grows with the days to expiry: the same strike over 60 days
	// needs twice the 30-day premium, 190 × 0.04 × 60/365 = 1.2493…, rounded up.
	got, err = unbounded.Select(ctx, []*gobs.OptionContract{
		contract("P190-far", "PUT", "190", far, "1.50", "1.60", "500"),
	}, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("200")})
	if err != nil {
		t.Fatal(err)
	}
	if !got.MinPremium.Equal(d("1.25")) {
		t.Errorf("60-day put min = %s, want 1.25", got.MinPremium)
	}
	// A 60-day mid of 1.05 earns less than 4% a year, though it would pass at 30 days.
	_, err = unbounded.Select(ctx, []*gobs.OptionContract{
		contract("P190-far-cheap", "PUT", "190", far, "1.00", "1.10", "500"),
	}, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("200")})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("select 60-day put below the annual floor = %v, want os.ErrNotExist", err)
	}

	// An adjusted contract doesn't cover the shares the levels are sized for.
	adjusted := contract("P190-adj", "PUT", "190", near, "1.00", "1.10", "500")
	adjusted.ContractSize = d("150")
	_, err = sel.Select(ctx, []*gobs.OptionContract{adjusted}, &Constraint{Underlying: "AAPL", OptionType: "PUT", ContractSize: d("100")})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("select adjusted contract = %v, want os.ErrNotExist", err)
	}

	// A contract the epoch bought back comes after every other candidate,
	// even a nearer expiry or better strike, but is still chosen when it is
	// the only one.
	boughtBack := func(id string) bool { return id == "P190-near" }
	got, err = unbounded.Select(ctx, []*gobs.OptionContract{
		contract("P190-near", "PUT", "190", near, "1.00", "1.10", "500"),
		contract("P180-near", "PUT", "180", near, "1.00", "1.10", "500"),
		contract("P195-far", "PUT", "195", far, "1.50", "1.60", "500"),
	}, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("200"), Last: boughtBack})
	if err != nil {
		t.Fatal(err)
	}
	if got.Contract.ContractID != "P180-near" {
		t.Errorf("put with P190-near bought back = %s, want P180-near", got.Contract.ContractID)
	}
	got, err = unbounded.Select(ctx, []*gobs.OptionContract{
		contract("P190-near", "PUT", "190", near, "1.00", "1.10", "500"),
	}, &Constraint{Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("200"), Last: boughtBack})
	if err != nil || got.Contract.ContractID != "P190-near" {
		t.Errorf("put with only P190-near = %v, %v; want P190-near", got, err)
	}

	if _, err := NewSelector("nonesuch", knobs); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("NewSelector(nonesuch) = %v", err)
	}
	if err := RegisterSelector(DefaultSelector, func(*gobs.WheelKnobs) (ContractSelector, error) { return nil, nil }); !errors.Is(err, os.ErrExist) {
		t.Errorf("re-registering the default = %v", err)
	}
}

// Explain reports each filtered contract against the first check it fails,
// and the rest in the order Select prefers them.
func TestKnobSelectorExplain(t *testing.T) {
	now := time.Date(2026, 11, 2, 15, 0, 0, 0, time.UTC)
	near := now.Add(30 * 24 * time.Hour)
	contract := func(id, typ, strike string, expiry time.Time, bid, ask, oi string) *gobs.OptionContract {
		return &gobs.OptionContract{
			ContractID: id, Underlying: "AAPL", OptionType: typ, Strike: d(strike),
			Expiry: expiry, ContractSize: d("100"), Bid: d(bid), Ask: d(ask), OpenInterest: d(oi),
		}
	}
	odd := contract("P180-odd", "PUT", "180", near, "1.00", "1.10", "500")
	odd.ContractSize = d("150")
	chain := []*gobs.OptionContract{
		nil,
		contract("C220", "CALL", "220", near, "1.00", "1.10", "500"),
		contract("P200", "PUT", "200", near, "2.00", "2.20", "500"),
		odd,
		contract("P190-old", "PUT", "190", now.Add(-time.Hour), "1.00", "1.10", "500"),
		contract("P190-soon", "PUT", "190", now.Add(5*24*time.Hour), "1.00", "1.10", "500"),
		contract("P190-far", "PUT", "190", now.Add(60*24*time.Hour), "1.50", "1.60", "500"),
		contract("P185-thin", "PUT", "185", near, "1.00", "1.10", "5"),
		contract("P185-nobid", "PUT", "185", near, "0", "0.10", "500"),
		contract("P195-wide", "PUT", "195", near, "1.00", "2.00", "500"),
		contract("P150-cheap", "PUT", "150", near, "0.10", "0.11", "500"),
		contract("P170-held", "PUT", "170", near, "1.00", "1.10", "500"),
		contract("P190", "PUT", "190", near, "1.00", "1.10", "500"),
		contract("P192-back", "PUT", "192", near, "1.00", "1.10", "500"),
		contract("P175", "PUT", "175", near, "1.00", "1.10", "500"),
	}
	knobs := &gobs.WheelKnobs{MinDTE: 20, MaxDTE: 45, MinOpenInterest: d("100"), MaxSpreadPct: d("20"), MinPremiumYield: d("0.04")}
	sel := NewKnobSelector(knobs)
	sel.now = func() time.Time { return now }
	c := &Constraint{
		Underlying: "AAPL", OptionType: "PUT", MaxStrike: d("195"), ContractSize: d("100"),
		Exclude: func(id string) bool { return id == "P170-held" },
		Last:    func(id string) bool { return id == "P192-back" },
	}
	x, err := sel.Explain(context.Background(), chain, c)
	if err != nil {
		t.Fatal(err)
	}

	want := []struct{ id, reason string }{
		{"", RejectNoID},
		{"C220", RejectOptionType},
		{"P200", RejectMaxStrike},
		{"P180-odd", RejectContractSize},
		{"P190-old", RejectExpired},
		{"P190-soon", RejectMinDTE},
		{"P190-far", RejectMaxDTE},
		{"P185-thin", RejectOpenInterest},
		{"P185-nobid", RejectQuote},
		{"P195-wide", RejectSpread},
		{"P150-cheap", RejectPremium},
		{"P170-held", RejectExcluded},
	}
	if len(x.Rejected) != len(want) {
		t.Fatalf("rejected %d contracts, want %d", len(x.Rejected), len(want))
	}
	for i, w := range want {
		r := x.Rejected[i]
		id := ""
		if r.Contract != nil {
			id = r.Contract.ContractID
		}
		if id != w.id || r.Reason != w.reason {
			t.Errorf("rejected[%d] = %s %q (%s), want %s %q", i, id, r.Reason, r.Detail, w.id, w.reason)
		}
	}
	if d := x.Rejected[2].Detail; d != "200 > 195" {
		t.Errorf("max strike detail = %q", d)
	}

	var got []string
	for _, s := range x.Candidates {
		got = append(got, s.Contract.ContractID)
	}
	if strings.Join(got, " ") != "P190 P175 P192-back" {
		t.Errorf("candidates = %v, want P190 P175 P192-back", got)
	}
	s, err := sel.Select(context.Background(), chain, c)
	if err != nil || s.Contract.ContractID != "P190" {
		t.Errorf("Select = %v, %v; want P190", s, err)
	}
}

// MaxAbsDelta is a ceiling on |delta|, puts' negative deltas included, and
// rules out contracts without a delta.
func TestKnobSelectorMaxAbsDelta(t *testing.T) {
	now := time.Date(2026, 11, 2, 15, 0, 0, 0, time.UTC)
	near := now.Add(30 * 24 * time.Hour)
	contract := func(id, typ, strike, delta string) *gobs.OptionContract {
		return &gobs.OptionContract{
			ContractID: id, Underlying: "SOXL", OptionType: typ, Strike: d(strike), Expiry: near,
			ContractSize: d("100"), Bid: d("1.00"), Ask: d("1.05"), OpenInterest: d("500"), Delta: d(delta),
		}
	}
	chain := []*gobs.OptionContract{
		contract("P40", "PUT", "40", "-0.447"),
		contract("P36", "PUT", "36", "-0.324"),
		contract("P35", "PUT", "35", "-0.295"),
		contract("P34", "PUT", "34", "0"),
		contract("C50", "CALL", "50", "0.31"),
		contract("C55", "CALL", "55", "0.25"),
	}
	sel := NewKnobSelector(&gobs.WheelKnobs{MaxAbsDelta: d("0.3")})
	sel.now = func() time.Time { return now }
	ctx := context.Background()

	x, err := sel.Explain(ctx, chain, &Constraint{Underlying: "SOXL", OptionType: "PUT", MaxStrike: d("40")})
	if err != nil {
		t.Fatal(err)
	}
	reasons := make(map[string]string)
	for _, r := range x.Rejected {
		reasons[r.Contract.ContractID] = r.Reason + " " + r.Detail
	}
	for id, want := range map[string]string{
		"P40": RejectDelta + " 0.447 > 0.3",
		"P36": RejectDelta + " 0.324 > 0.3",
		"P34": RejectNoDelta + " ",
	} {
		if reasons[id] != want {
			t.Errorf("%s rejected as %q, want %q", id, reasons[id], want)
		}
	}
	if len(x.Candidates) != 1 || x.Candidates[0].Contract.ContractID != "P35" {
		t.Errorf("put candidates = %v, want only P35", x.Candidates)
	}

	got, err := sel.Select(ctx, chain, &Constraint{Underlying: "SOXL", OptionType: "CALL", MinStrike: d("45")})
	if err != nil || got.Contract.ContractID != "C55" {
		t.Errorf("call = %v, %v; want C55", got, err)
	}

	// Zero means no limit: the strike nearest the levels wins, delta or not.
	sel.knobs.MaxAbsDelta = d("0")
	got, err = sel.Select(ctx, chain, &Constraint{Underlying: "SOXL", OptionType: "PUT", MaxStrike: d("40")})
	if err != nil || got.Contract.ContractID != "P40" {
		t.Errorf("put without a ceiling = %v, %v; want P40", got, err)
	}
}
