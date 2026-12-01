// Copyright (c) 2026 Deepak Vankadaru

package gobs

import (
	"time"

	"github.com/shopspring/decimal"
)

type GreelerState struct {
	V1 *GreelerStateV1
}

type GreelerStateV1 struct {
	// Options is runtime-mutable via SetOption but never written by trading,
	// so it belongs to neither Config nor Progress.
	Options map[string]string

	Config   *GreelConfig
	Progress *GreelProgress
}

// GreelConfig is fixed at creation; Load rebuilds the greeler from it alone.
type GreelConfig struct {
	ProductID    string
	AccountName  string
	ExchangeName string

	// GridLevels are in ascending price order and never reordered.
	GridLevels []*Pair

	GridPct       decimal.Decimal
	FarPct        decimal.Decimal
	HysteresisPct decimal.Decimal
	DwellTime     time.Duration // threshold for the open epoch's dwell clock

	ContractSelector string // registered implementation name; empty means the default
	WheelKnobs       *WheelKnobs
}

// GreelProgress is everything trading writes.
type GreelProgress struct {
	// Epochs is never empty; a child is recorded here before it can place an order.
	Epochs []*GreelEpoch
}

type WheelKnobs struct {
	MaxAbsDelta     decimal.Decimal // highest |delta| to write, puts and calls alike; zero means no limit
	MinDTE, MaxDTE  int
	MinPremiumYield decimal.Decimal // annual fraction of the strike, over the contract's days to expiry
	MinOpenInterest decimal.Decimal
	MaxSpreadPct    decimal.Decimal

	RepriceStep     decimal.Decimal // fraction of the bid-ask spread per step
	RepriceInterval time.Duration
}

type GreelEpoch struct {
	Mode    string // "grid" or "wheel"
	StartAt time.Time

	// PositionIDs are the wheel epoch's positions in order, one contract
	// each. Every one but the last ended "closed": a buy-back moves the
	// epoch on to its next position (greel/buyback-story.md). Wheel epochs
	// only.
	PositionIDs []string

	// AssignedLot is the tax lot a put assignment brought in, once the
	// greeler has found it; wheel epochs whose put was assigned only.
	AssignedLot TaxLotID

	// The dwell clock changes only while this is the last epoch.
	PendingFlip   string // "", "wheel-put", "wheel-call" or "grid"
	PendingFlipAt time.Time

	LevelLimiterIDs [][]string // grid epochs only; indexed like GridLevels
}
