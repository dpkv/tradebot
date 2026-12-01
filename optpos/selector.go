// Copyright (c) 2026 Deepak Vankadaru

package optpos

import (
	"context"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/bvk/tradebot/gobs"
	"github.com/shopspring/decimal"
)

// DefaultSelector is the name an empty selector name resolves to.
const DefaultSelector = "default"

// SelectorFactory builds a selector from the owning greeler's persisted
// knobs, so a restart rebuilds the same behavior.
type SelectorFactory func(knobs *gobs.WheelKnobs) (ContractSelector, error)

var (
	selectorsMu sync.Mutex
	selectors   = map[string]SelectorFactory{
		DefaultSelector: func(knobs *gobs.WheelKnobs) (ContractSelector, error) {
			return NewKnobSelector(knobs), nil
		},
	}
)

// RegisterSelector adds a compiled-in selector implementation by name.
func RegisterSelector(name string, f SelectorFactory) error {
	selectorsMu.Lock()
	defer selectorsMu.Unlock()
	if name == "" || f == nil {
		return fmt.Errorf("selector name or factory is empty: %w", os.ErrInvalid)
	}
	if _, ok := selectors[name]; ok {
		return fmt.Errorf("selector %q is already registered: %w", name, os.ErrExist)
	}
	selectors[name] = f
	return nil
}

// NewSelector builds the selector registered under name; empty means
// DefaultSelector.
func NewSelector(name string, knobs *gobs.WheelKnobs) (ContractSelector, error) {
	if name == "" {
		name = DefaultSelector
	}
	selectorsMu.Lock()
	f, ok := selectors[name]
	selectorsMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("contract selector %q is not registered: %w", name, os.ErrNotExist)
	}
	return f(knobs)
}

// KnobSelector is the default selector. It filters the chain by the
// constraint and the knobs, then picks the strike nearest the levels (the
// highest put, the lowest call) at the nearest expiry, choosing a contract
// the constraint's Last claims only when nothing else qualifies.
//
// MaxAbsDelta is a ceiling on the delta without its sign (a put's is
// negative): a contract above it is filtered out, and so is one without a
// delta. Zero means no limit.
type KnobSelector struct {
	knobs gobs.WheelKnobs
	now   func() time.Time
}

func NewKnobSelector(knobs *gobs.WheelKnobs) *KnobSelector {
	v := &KnobSelector{now: time.Now}
	if knobs != nil {
		v.knobs = *knobs
	}
	return v
}

// minTick is the smallest premium worth selling for.
var minTick = decimal.RequireFromString("0.01")

// Select returns the best candidate. MinPremium is the premium that earns
// MinPremiumYield (an annual fraction of the strike) over the contract's
// days to expiry, rounded up to the cent and at least one cent.
func (v *KnobSelector) Select(ctx context.Context, chain []*gobs.OptionContract, c *Constraint) (*Selection, error) {
	x, err := v.Explain(ctx, chain, c)
	if err != nil {
		return nil, err
	}
	if len(x.Candidates) == 0 {
		return nil, fmt.Errorf("no %s contract for %s matches the constraint and knobs: %w", c.OptionType, c.Underlying, os.ErrNotExist)
	}
	return x.Candidates[0], nil
}

// Rejection is a contract the selector filtered out, and why.
type Rejection struct {
	Contract *gobs.OptionContract // nil for a nil chain entry

	// Reason is the check that failed, one of the Reject* names; Detail
	// has the values it compared.
	Reason string
	Detail string
}

// The checks a contract can fail, in the order the selector applies them.
// A contract is reported against the first one it fails.
const (
	RejectNoID         = "no contract ID"
	RejectUnderlying   = "other underlying"
	RejectOptionType   = "other option type"
	RejectMaxStrike    = "strike above max"
	RejectMinStrike    = "strike below min"
	RejectContractSize = "other contract size"
	RejectExpired      = "expired"
	RejectMinDTE       = "too few days to expiry"
	RejectMaxDTE       = "too many days to expiry"
	RejectOpenInterest = "open interest too low"
	RejectQuote        = "no usable quote"
	RejectSpread       = "spread too wide"
	RejectNoDelta      = "no delta"
	RejectDelta        = "delta too high"
	RejectPremium      = "premium below floor"
	RejectExcluded     = "held by a sibling"
)

// RejectReasons lists the Reject* names in the order they are checked.
var RejectReasons = []string{
	RejectNoID, RejectUnderlying, RejectOptionType, RejectMaxStrike, RejectMinStrike,
	RejectContractSize, RejectExpired, RejectMinDTE, RejectMaxDTE, RejectOpenInterest,
	RejectQuote, RejectSpread, RejectNoDelta, RejectDelta, RejectPremium, RejectExcluded,
}

// Explanation is how the selector judged a chain.
type Explanation struct {
	Now time.Time

	// Rejected are the contracts filtered out, in chain order.
	Rejected []*Rejection

	// Candidates are the contracts that qualified, in preference order:
	// Select picks the first.
	Candidates []*Selection
}

// Explain judges every contract in chain the way Select does, and reports
// the ones it filters out with the reason as well as the ones that remain,
// best first.
func (v *KnobSelector) Explain(ctx context.Context, chain []*gobs.OptionContract, c *Constraint) (*Explanation, error) {
	if c == nil {
		return nil, fmt.Errorf("constraint is nil: %w", os.ErrInvalid)
	}
	x := &Explanation{Now: v.now()}
	for _, contract := range chain {
		sel, reason, detail := v.candidate(x.Now, contract, c)
		if sel == nil {
			x.Rejected = append(x.Rejected, &Rejection{Contract: contract, Reason: reason, Detail: detail})
			continue
		}
		x.Candidates = append(x.Candidates, sel)
	}
	sort.SliceStable(x.Candidates, func(i, j int) bool {
		a, b := x.Candidates[i].Contract, x.Candidates[j].Contract
		// Contracts the epoch bought back come after every other one.
		if c.Last != nil {
			if la, lb := c.Last(a.ContractID), c.Last(b.ContractID); la != lb {
				return lb
			}
		}
		if !a.Expiry.Equal(b.Expiry) {
			return a.Expiry.Before(b.Expiry)
		}
		if a.OptionType == "PUT" {
			return a.Strike.GreaterThan(b.Strike)
		}
		return a.Strike.LessThan(b.Strike)
	})
	return x, nil
}

// DTE is the whole days from now to the contract's expiry, as the selector
// counts them.
func DTE(now time.Time, contract *gobs.OptionContract) int {
	return int(contract.Expiry.Sub(now).Hours() / 24)
}

// candidate returns the contract's selection, or nil with the first check
// it fails and the values compared.
func (v *KnobSelector) candidate(now time.Time, contract *gobs.OptionContract, c *Constraint) (*Selection, string, string) {
	if contract == nil || contract.ContractID == "" {
		return nil, RejectNoID, ""
	}
	if c.Underlying != "" && contract.Underlying != c.Underlying {
		return nil, RejectUnderlying, fmt.Sprintf("%s, want %s", contract.Underlying, c.Underlying)
	}
	if c.OptionType != "" && contract.OptionType != c.OptionType {
		return nil, RejectOptionType, fmt.Sprintf("%s, want %s", contract.OptionType, c.OptionType)
	}
	if c.MaxStrike.IsPositive() && contract.Strike.GreaterThan(c.MaxStrike) {
		return nil, RejectMaxStrike, fmt.Sprintf("%s > %s", contract.Strike, c.MaxStrike)
	}
	if c.MinStrike.IsPositive() && contract.Strike.LessThan(c.MinStrike) {
		return nil, RejectMinStrike, fmt.Sprintf("%s < %s", contract.Strike, c.MinStrike)
	}
	if c.ContractSize.IsPositive() && !contract.ContractSize.Equal(c.ContractSize) {
		return nil, RejectContractSize, fmt.Sprintf("%s, want %s", contract.ContractSize, c.ContractSize)
	}

	dte := DTE(now, contract)
	if !contract.Expiry.After(now) {
		return nil, RejectExpired, fmt.Sprintf("expired %s", contract.Expiry.Format(time.DateOnly))
	}
	if dte < v.knobs.MinDTE {
		return nil, RejectMinDTE, fmt.Sprintf("%d < %d", dte, v.knobs.MinDTE)
	}
	if v.knobs.MaxDTE > 0 && dte > v.knobs.MaxDTE {
		return nil, RejectMaxDTE, fmt.Sprintf("%d > %d", dte, v.knobs.MaxDTE)
	}
	if contract.OpenInterest.LessThan(v.knobs.MinOpenInterest) {
		return nil, RejectOpenInterest, fmt.Sprintf("%s < %s", contract.OpenInterest, v.knobs.MinOpenInterest)
	}
	if !contract.Bid.IsPositive() || contract.Ask.LessThan(contract.Bid) {
		return nil, RejectQuote, fmt.Sprintf("bid %s ask %s", contract.Bid, contract.Ask)
	}
	mid := contract.Bid.Add(contract.Ask).Div(decimal.NewFromInt(2))
	if v.knobs.MaxSpreadPct.IsPositive() {
		spreadPct := contract.Ask.Sub(contract.Bid).Mul(decimal.NewFromInt(100)).Div(mid)
		if spreadPct.GreaterThan(v.knobs.MaxSpreadPct) {
			return nil, RejectSpread, fmt.Sprintf("%s%% > %s%%", spreadPct.StringFixed(1), v.knobs.MaxSpreadPct)
		}
	}
	if v.knobs.MaxAbsDelta.IsPositive() {
		if contract.Delta.IsZero() {
			return nil, RejectNoDelta, ""
		}
		if delta := contract.Delta.Abs(); delta.GreaterThan(v.knobs.MaxAbsDelta) {
			return nil, RejectDelta, fmt.Sprintf("%s > %s", delta.StringFixed(3), v.knobs.MaxAbsDelta)
		}
	}
	minPremium := decimal.Max(annualFloor(v.knobs.MinPremiumYield, contract.Strike, dte), minTick)
	if mid.LessThan(minPremium) {
		return nil, RejectPremium, fmt.Sprintf("mid %s < %s", mid.StringFixed(3), minPremium)
	}
	// Exclude claims every contract it doesn't exclude, so it is asked last,
	// only about a contract this selector would pick.
	if c.Exclude != nil && c.Exclude(contract.ContractID) {
		return nil, RejectExcluded, ""
	}
	return &Selection{Contract: contract, MinPremium: minPremium}, "", ""
}

// daysPerYear annualizes premium yields over calendar days to expiry.
var daysPerYear = decimal.NewFromInt(365)

// annualFloor is the per-share premium that earns yield, an annual fraction
// of the strike, over dte days, rounded up to the cent so the floor shown
// and ordered is a price. A contract expiring today counts as one day.
func annualFloor(yield, strike decimal.Decimal, dte int) decimal.Decimal {
	days := decimal.NewFromInt(int64(max(dte, 1)))
	return yield.Mul(strike).Mul(days).Div(daysPerYear).RoundCeil(2)
}

// AnnualYield is the annual fraction of the strike that premium earns over
// dte days, the inverse of the selector's floor.
func AnnualYield(premium, strike decimal.Decimal, dte int) decimal.Decimal {
	if !strike.IsPositive() {
		return decimal.Zero
	}
	days := decimal.NewFromInt(int64(max(dte, 1)))
	return premium.Div(strike).Mul(daysPerYear).Div(days)
}
