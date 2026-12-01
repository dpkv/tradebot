// Copyright (c) 2026 Deepak Vankadaru

package greel

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/bvk/tradebot/gobs"
	"github.com/bvk/tradebot/greeler"
	"github.com/bvk/tradebot/optpos"
	"github.com/bvk/tradebot/subcmds/defaults"
	subcmdsetrade "github.com/bvk/tradebot/subcmds/etrade"
	"github.com/shopspring/decimal"
	"github.com/visvasity/cli"
)

// GreelerSelector runs the default contract selector over a live chain with
// the constraint and knobs a greeler would give it, and prints how it judged
// each contract.
type GreelerSelector struct {
	secretsPath string

	product    string
	optionType string

	maxStrike    decimal.Decimal
	minStrike    decimal.Decimal
	contractSize decimal.Decimal
	exclude      string
	last         string

	maxAbsDelta        decimal.Decimal
	minDTE, maxDTE     int
	minPremiumYieldPct decimal.Decimal
	minOpenInterest    decimal.Decimal
	maxSpreadPct       decimal.Decimal

	all bool
}

func (c *GreelerSelector) Command() (string, *flag.FlagSet, cli.CmdFunc) {
	fset := flag.NewFlagSet("selector", flag.ContinueOnError)
	fset.StringVar(&c.secretsPath, "secrets-file", filepath.Join(defaults.DataDir(), "secrets.json"), "path to secrets.json file")

	fset.StringVar(&c.product, "product", "", "underlying stock product id (required)")
	fset.StringVar(&c.optionType, "option-type", "", "PUT or CALL (required)")

	c.contractSize = greeler.ContractShares
	fset.Var(decimalValue{&c.maxStrike}, "max-strike", "highest put strike, the greeler's lowest buy price; 0 means no bound")
	fset.Var(decimalValue{&c.minStrike}, "min-strike", "lowest call strike, the greeler's highest sell price; 0 means no bound")
	fset.Var(decimalValue{&c.contractSize}, "contract-size", "shares per contract; 0 means any")
	fset.StringVar(&c.exclude, "exclude", "", "comma-separated contract IDs sibling greelers hold")
	fset.StringVar(&c.last, "last", "", "comma-separated contract IDs the wheel epoch bought back, chosen only when nothing else qualifies")

	fset.Var(decimalValue{&c.maxAbsDelta}, "max-abs-delta", "highest delta without its sign, for puts and calls alike; 0 means no limit")
	fset.IntVar(&c.minDTE, "min-dte", 0, "fewest days to expiry")
	fset.IntVar(&c.maxDTE, "max-dte", 0, "most days to expiry; 0 means no upper bound")
	fset.Var(decimalValue{&c.minPremiumYieldPct}, "min-premium-yield-pct", "smallest premium as an annualized pct of the strike")
	fset.Var(decimalValue{&c.minOpenInterest}, "min-open-interest", "smallest open interest; 0 means no filter")
	fset.Var(decimalValue{&c.maxSpreadPct}, "max-spread-pct", "widest bid-ask spread as a pct of the mid; 0 means no filter")

	fset.BoolVar(&c.all, "all", false, "list every filtered contract, not only the ones that passed the type, strike and expiry checks")
	return "selector", fset, cli.CmdFunc(c.Run)
}

func (c *GreelerSelector) Purpose() string {
	return "Shows which option contracts a greeler's selector would filter out, keep and pick"
}

func (c *GreelerSelector) Description() string {
	return `

Command "selector" fetches the product's option chain from E*TRADE and runs
the default contract selector over it with the given constraint and wheel
knobs, the same ones "greeler add" takes. It places no orders and needs no
server.

It prints how many contracts each check filtered out, the contracts that
passed the option type, strike and expiry checks but failed a later one
(all filtered contracts with --all), the contracts that remain in the order
the selector prefers them, and the one it would pick.

A greeler writing a put passes its lowest buy price as --max-strike; one
writing a call passes its highest sell price as --min-strike.

`
}

func (c *GreelerSelector) Run(ctx context.Context, args []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) != 0 {
		return fmt.Errorf("this command takes no arguments")
	}
	if c.product == "" {
		return fmt.Errorf("--product flag is required")
	}
	c.optionType = strings.ToUpper(c.optionType)
	if c.optionType != "PUT" && c.optionType != "CALL" {
		return fmt.Errorf("--option-type must be PUT or CALL")
	}

	client, err := subcmdsetrade.NewCommandClient(ctx, c.secretsPath)
	if err != nil {
		return err
	}
	defer client.Close()

	chain, err := client.GetOptionsChain(ctx, c.product)
	if err != nil {
		return fmt.Errorf("could not get option chain for %s: %w", c.product, err)
	}

	knobs := &gobs.WheelKnobs{
		MaxAbsDelta:     c.maxAbsDelta,
		MinDTE:          c.minDTE,
		MaxDTE:          c.maxDTE,
		MinPremiumYield: c.minPremiumYieldPct.Div(d100),
		MinOpenInterest: c.minOpenInterest,
		MaxSpreadPct:    c.maxSpreadPct,
	}
	exclude, last := idList(c.exclude), idList(c.last)
	cons := &optpos.Constraint{
		Underlying:   c.product,
		OptionType:   c.optionType,
		MaxStrike:    c.maxStrike,
		MinStrike:    c.minStrike,
		ContractSize: c.contractSize,
	}
	if len(exclude) > 0 {
		cons.Exclude = func(id string) bool { return slices.Contains(exclude, id) }
	}
	if len(last) > 0 {
		cons.Last = func(id string) bool { return slices.Contains(last, id) }
	}

	x, err := optpos.NewKnobSelector(knobs).Explain(ctx, chain, cons)
	if err != nil {
		return err
	}
	printSelection(os.Stdout, x, len(chain), cons, knobs, last, c.all)
	return nil
}

// idList splits a comma-separated flag into its non-empty entries.
func idList(s string) []string {
	var ids []string
	for _, id := range strings.Split(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// nearMiss reports whether a contract failing reason got past the option
// type, strike and expiry checks: those are the contracts worth seeing one
// by one.
func nearMiss(reason string) bool {
	return slices.Index(optpos.RejectReasons, reason) >= slices.Index(optpos.RejectReasons, optpos.RejectOpenInterest)
}

// printSelection prints the inputs, the filtered contracts by reason, the
// contracts that remain in preference order, and the selection.
func printSelection(w io.Writer, x *optpos.Explanation, nchain int, c *optpos.Constraint, k *gobs.WheelKnobs, last []string, all bool) {
	fmt.Fprintf(w, "Time: %s\n", x.Now.Format("2006-01-02 15:04 MST"))
	fmt.Fprintf(w, "Constraint: %s %s", c.Underlying, c.OptionType)
	if c.MaxStrike.IsPositive() {
		fmt.Fprintf(w, ", strike <= %s", c.MaxStrike)
	}
	if c.MinStrike.IsPositive() {
		fmt.Fprintf(w, ", strike >= %s", c.MinStrike)
	}
	if c.ContractSize.IsPositive() {
		fmt.Fprintf(w, ", %s shares per contract", c.ContractSize)
	}
	fmt.Fprintln(w)
	maxDTE := "no limit"
	if k.MaxDTE > 0 {
		maxDTE = fmt.Sprint(k.MaxDTE)
	}
	maxDelta := "no limit"
	if k.MaxAbsDelta.IsPositive() {
		maxDelta = k.MaxAbsDelta.String()
	}
	fmt.Fprintf(w, "Knobs: days to expiry %d to %s, max abs delta %s, min premium yield %s%% a year, min open interest %s, max spread %s%% of mid\n",
		k.MinDTE, maxDTE, maxDelta, k.MinPremiumYield.Mul(d100), k.MinOpenInterest, k.MaxSpreadPct)
	fmt.Fprintln(w)

	fmt.Fprintf(w, "Chain: %d contracts, %d filtered out, %d remain\n", nchain, len(x.Rejected), len(x.Candidates))
	if len(x.Rejected) > 0 {
		counts := make(map[string]int)
		for _, r := range x.Rejected {
			counts[r.Reason]++
		}
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Filtered out, by the first check each contract failed:")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, reason := range optpos.RejectReasons {
			if n := counts[reason]; n > 0 {
				fmt.Fprintf(tw, "  %s\t%d\n", reason, n)
			}
		}
		tw.Flush()
	}

	var shown []*optpos.Rejection
	for _, r := range x.Rejected {
		if r.Contract != nil && (all || nearMiss(r.Reason)) {
			shown = append(shown, r)
		}
	}
	if len(shown) > 0 {
		fmt.Fprintln(w)
		if all {
			fmt.Fprintln(w, "Filtered contracts:")
		} else {
			fmt.Fprintln(w, "Filtered after passing the type, strike and expiry checks:")
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  Contract\tExpiry\tDTE\tStrike\tBid\tAsk\tDelta\tTheta\tIV%\tOI\tReason\tDetail")
		for _, r := range shown {
			k := r.Contract
			fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ContractID, k.Expiry.Format(time.DateOnly),
				optpos.DTE(x.Now, k), k.Strike, k.Bid.StringFixed(2), k.Ask.StringFixed(2), k.Delta.StringFixed(3), k.Theta.StringFixed(3),
				k.ImpliedVolatility.Mul(d100).StringFixed(1), k.OpenInterest, r.Reason, r.Detail)
		}
		tw.Flush()
	}

	fmt.Fprintln(w)
	if len(x.Candidates) == 0 {
		fmt.Fprintln(w, "Remaining: none, so nothing is selected.")
		return
	}
	fmt.Fprintln(w, "Remaining, in the order the selector prefers them:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  #\tContract\tExpiry\tDTE\tStrike\tBid\tAsk\tMid\tSpread%\tDelta\tTheta\tIV%\tOI\tMinPremium\tYieldAtMid%\tNote")
	for i, s := range x.Candidates {
		k := s.Contract
		dte := optpos.DTE(x.Now, k)
		mid := k.Bid.Add(k.Ask).Div(decimal.NewFromInt(2))
		spread := k.Ask.Sub(k.Bid).Mul(d100).Div(mid)
		yield := optpos.AnnualYield(mid, k.Strike, dte).Mul(d100)
		var note string
		if slices.Contains(last, k.ContractID) {
			note = "bought back"
		}
		fmt.Fprintf(tw, "  %d\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", i+1, k.ContractID, k.Expiry.Format(time.DateOnly), dte,
			k.Strike, k.Bid.StringFixed(2), k.Ask.StringFixed(2), mid.StringFixed(3), spread.StringFixed(1), k.Delta.StringFixed(3),
			k.Theta.StringFixed(3), k.ImpliedVolatility.Mul(d100).StringFixed(1), k.OpenInterest, s.MinPremium, yield.StringFixed(1), note)
	}
	tw.Flush()

	sel := x.Candidates[0]
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Selected: %s, strike %s expiring %s, sold for at least %s a share.\n",
		sel.Contract.ContractID, sel.Contract.Strike, sel.Contract.Expiry.Format(time.DateOnly), sel.MinPremium)
}
