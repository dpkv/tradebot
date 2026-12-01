// Copyright (c) 2026 Deepak Vankadaru

// Package greeler runs one greel: a band of grid levels traded through stock
// limiters while spot is near, and one written option over the same levels
// while spot is far.
package greeler

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/bvk/tradebot/approval"
	"github.com/bvk/tradebot/exchange"
	"github.com/bvk/tradebot/gobs"
	"github.com/bvk/tradebot/kvutil"
	"github.com/bvk/tradebot/limiter"
	"github.com/bvk/tradebot/optpos"
	"github.com/bvk/tradebot/point"
	"github.com/bvk/tradebot/trader"
	"github.com/bvkgo/kv"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

const DefaultKeyspace = "/greelers/"

// ContractShares is the shares one contract covers; a greeler's levels must
// add up to at least this much.
var ContractShares = decimal.NewFromInt(100)

// position is what the greeler needs from an optpos.Position.
type position interface {
	UID() string
	Outcome() string
	Assignment() *gobs.AssignmentFact
	Contract() *gobs.OptionContract
	Facts() *optpos.Facts
	Open(ctx, fctx context.Context, c *optpos.Constraint) error
	Check(ctx, fctx context.Context, c *optpos.Constraint) error
	Abandon(ctx context.Context) error
	Stop(ctx context.Context) error
	Save(ctx context.Context, rw kv.ReadWriter) error
}

// epoch is a gobs.GreelEpoch with its children once Run has loaded them.
type epoch struct {
	gobs.GreelEpoch

	positions []position           // wheel epochs; index-aligned with PositionIDs, nil until loaded
	facts     []*optpos.Facts      // wheel epochs; index-aligned with PositionIDs, what accounting reads, guarded by mu
	optType   string               // current wheel epoch: "PUT" or "CALL", in memory only
	limiters  [][]*limiter.Limiter // grid epochs; index-aligned with LevelLimiterIDs
}

// position is the wheel epoch's last position: the only one that can be
// open, assigned, expired or unfilled. Nil until loaded.
func (e *epoch) position() position {
	if len(e.positions) == 0 {
		return nil
	}
	return e.positions[len(e.positions)-1]
}

// lastFacts is the last position's facts, nil if not read yet. Called
// with mu held.
func (e *epoch) lastFacts() *optpos.Facts {
	if len(e.facts) == 0 {
		return nil
	}
	return e.facts[len(e.facts)-1]
}

// positionID is the wheel epoch's last position's UID.
func (e *epoch) positionID() string {
	if len(e.PositionIDs) == 0 {
		return ""
	}
	return e.PositionIDs[len(e.PositionIDs)-1]
}

// positionUID names wheel epoch ei's n-th position.
func positionUID(greeler string, ei, n int) string {
	return path.Join(greeler, fmt.Sprintf("epoch-%06d/pos-%03d", ei, n))
}

// Greeler runs one greel: it derives per-level posture from spot, limiter
// fills, and the outcomes its positions report. A job (trader.Trader), so
// it runs standalone; under a ladder, the ladder drives it.
type Greeler struct {
	runtimeLock sync.Mutex

	uid string
	cfg *gobs.GreelConfig

	levels []*point.Pair // cfg.GridLevels, ascending price order

	selector optpos.ContractSelector // rebuilt from cfg in New/Load

	// mu guards epochs and the children in them against readers (Actions,
	// GetSummary, DerivedStock) while Run appends. Only Run writes.
	mu       sync.Mutex
	epochs   []*epoch // last entry is current
	loaded   bool     // children of every epoch are loaded
	holdings []decimal.Decimal

	// held is the contract the current position sells or holds, for the
	// ladder's sibling exclusion; heldKnown is set once New or Load has
	// worked it out.
	held      string
	heldKnown bool

	// exclude and admit are set by the ladder; nil standalone.
	exclude func(contractID string) bool
	admit   func(optionType string, exposure decimal.Decimal) bool

	freezeGridOpt, freezeWheelOpt, retireOpt bool

	// manualApprovalOpt is wheel-approval=manual; approver is the runtime's
	// Approver while Run has it set, handed to every position, as is
	// messenger.
	manualApprovalOpt bool
	approver          approval.Approver
	messenger         optpos.Messenger

	// opened is true once Abandon reported the current position's opening
	// order filled; in memory only.
	opened bool

	// Overridable in tests.
	now          func() time.Time
	interval     time.Duration
	newPosition  func(uid string, optEx exchange.OptionsAccount, db kv.Database) position
	loadPosition func(ctx context.Context, uid string, r kv.Reader, optEx exchange.OptionsAccount, db kv.Database) (position, error)
}

var _ trader.Trader = &Greeler{}

// New creates a greeler born inside a grid epoch. The config is copied.
func New(uid string, cfg *gobs.GreelConfig) (*Greeler, error) {
	if cfg == nil {
		return nil, fmt.Errorf("greeler config is nil")
	}
	v, err := newGreeler(uid, cfg)
	if err != nil {
		return nil, err
	}
	v.epochs = []*epoch{v.newGridEpoch(v.now())}
	v.loaded = true
	v.heldKnown = true
	return v, nil
}

func newGreeler(uid string, cfg *gobs.GreelConfig) (*Greeler, error) {
	dup := *cfg
	// Configs from before accounts name only the exchange.
	if dup.AccountName == "" {
		dup.AccountName = dup.ExchangeName
	}
	dup.ExchangeName = exchange.FromAccountName(dup.AccountName)
	dup.GridLevels = nil
	for i, p := range cfg.GridLevels {
		if p == nil {
			return nil, fmt.Errorf("greeler grid level %d is nil: %w", i, os.ErrInvalid)
		}
		pp := *p
		dup.GridLevels = append(dup.GridLevels, &pp)
	}
	if cfg.WheelKnobs != nil {
		knobs := *cfg.WheelKnobs
		dup.WheelKnobs = &knobs
	}
	v := &Greeler{uid: uid, cfg: &dup}
	for _, p := range dup.GridLevels {
		v.levels = append(v.levels, point.NewPairFromGobPair(p))
	}
	if err := v.check(); err != nil {
		return nil, err
	}
	selector, err := optpos.NewSelector(dup.ContractSelector, dup.WheelKnobs)
	if err != nil {
		return nil, err
	}
	v.selector = selector
	v.setDefaults()
	return v, nil
}

func (v *Greeler) setDefaults() {
	v.now = time.Now
	v.interval = 10 * time.Second
	v.newPosition = func(uid string, optEx exchange.OptionsAccount, db kv.Database) position {
		p := optpos.New(uid, v.cfg.AccountName, v.cfg.ProductID, v.selector, v.cfg.WheelKnobs, optEx, db)
		p.SetApprover(v.approver, v.uid)
		p.SetMessenger(v.messenger)
		return p
	}
	v.loadPosition = func(ctx context.Context, uid string, r kv.Reader, optEx exchange.OptionsAccount, db kv.Database) (position, error) {
		p, err := optpos.Load(ctx, uid, r, v.selector, v.cfg.WheelKnobs, optEx, db)
		if err != nil {
			return nil, err
		}
		p.SetApprover(v.approver, v.uid)
		p.SetMessenger(v.messenger)
		return p, nil
	}
}

func (v *Greeler) check() error {
	if err := checkUID(v.uid); err != nil {
		return err
	}
	return CheckConfig(v.cfg)
}

func (v *Greeler) newGridEpoch(now time.Time) *epoch {
	return &epoch{
		GreelEpoch: gobs.GreelEpoch{
			Mode:            "grid",
			StartAt:         now,
			LevelLimiterIDs: make([][]string, len(v.levels)),
		},
		limiters: make([][]*limiter.Limiter, len(v.levels)),
	}
}

func (v *Greeler) String() string {
	return "greeler:" + v.uid
}

func (v *Greeler) LogValue() slog.Value {
	return slog.StringValue(v.uid)
}

func (v *Greeler) UID() string { return v.uid }

func (v *Greeler) ProductID() string { return v.cfg.ProductID }

func (v *Greeler) AccountName() string { return v.cfg.AccountName }

func (v *Greeler) ExchangeName() string { return v.cfg.ExchangeName }

// Mode is the current epoch's mode, "grid" or "wheel".
func (v *Greeler) Mode() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.epochs[len(v.epochs)-1].Mode
}

// SetExclude installs the ladder's sibling contract exclusion. Call it
// only while the greeler isn't running.
func (v *Greeler) SetExclude(exclude func(contractID string) bool) {
	v.exclude = exclude
}

// SetAdmit installs the ladder's risk gates: admit reports whether the
// greeler may flip to wheel mode to write one contract of optionType with
// exposure (put collateral at the strike bound; zero for a call), and
// reserves the room if so. Call it only while the greeler isn't running.
func (v *Greeler) SetAdmit(admit func(optionType string, exposure decimal.Decimal) bool) {
	v.admit = admit
}

// Commitment is the option the current wheel epoch writes, "PUT" or
// "CALL", and its exposure, or "" in grid mode or once the position has
// ended. A position bought back still counts: the next one replaces it.
// Like HeldContract, it is known from New or Load on.
func (v *Greeler) Commitment() (optionType string, exposure decimal.Decimal) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e := v.epochs[len(v.epochs)-1]
	if e.Mode != "wheel" {
		return "", decimal.Zero
	}
	if f := e.lastFacts(); f != nil && f.Outcome != "" && f.Outcome != "closed" {
		return "", decimal.Zero
	}
	return e.optType, v.exposure(e.optType)
}

// exposure is the cash a contract of optionType could take if assigned: a
// put's strike bound times the contract's shares; a call is covered.
func (v *Greeler) exposure(optionType string) decimal.Decimal {
	if optionType != "PUT" {
		return decimal.Zero
	}
	return v.lowestBuy().Mul(ContractShares)
}

// HeldContract is the contract ID the current position is selling or
// holds, empty when there is none. known is false until New or Load has
// worked it out, so the answer can't be trusted yet.
func (v *Greeler) HeldContract() (id string, known bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.held, v.heldKnown
}

// Wheel contract states, as WheelContract reports them.
const (
	ContractSold     = "sold"     // a sell-to-open order filled
	ContractSelling  = "selling"  // chosen and being sold; nothing filled yet
	ContractProposed = "proposed" // waiting for approval; no order yet
)

// WheelContract reports the wheel epoch's last position from its saved
// facts: its contract and state, one of the Contract* states or the
// position's outcome ("expired", "assigned", "closed") until the greeler
// moves on. Both are empty in grid mode or before the position picks a
// contract. Unlike HeldContract, it tells a contract sold at the broker
// from one the position is only trying to sell.
func (v *Greeler) WheelContract() (id, state string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e := v.epochs[len(v.epochs)-1]
	if e.Mode != "wheel" {
		return "", ""
	}
	if f := e.lastFacts(); f != nil && f.ContractID != "" {
		switch {
		case f.Outcome != "":
			return f.ContractID, f.Outcome
		case len(f.Premiums) > 0:
			return f.ContractID, ContractSold
		default:
			return f.ContractID, ContractSelling
		}
	}
	if v.held != "" {
		return v.held, ContractProposed
	}
	return "", ""
}

// proposer is a position that may hold a contract waiting for approval.
type proposer interface {
	Proposal() *gobs.OptProposal
}

// updateHeld records pos's contract as held while pos hasn't ended. A first
// contract waiting for approval counts as held, so siblings don't propose it
// too.
func (v *Greeler) updateHeld(pos position) {
	held := ""
	if pos != nil && pos.Outcome() == "" {
		if c := pos.Contract(); c != nil {
			held = c.ContractID
		} else if pp, ok := pos.(proposer); ok {
			if p := pp.Proposal(); p != nil && p.Contract != nil {
				held = p.Contract.ContractID
			}
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.held, v.heldKnown = held, true
}

// DerivedStock is the greeler's stock inventory as of Run's last
// derivation: every level's holding, summed. ok is false before Run first
// derives it.
func (v *Greeler) DerivedStock() (sum decimal.Decimal, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, h := range v.holdings {
		sum = sum.Add(h)
	}
	return sum, v.holdings != nil
}

// BudgetAt is the cash every level needs to hold its buy at once.
func (v *Greeler) BudgetAt(feePct decimal.Decimal) decimal.Decimal {
	var sum decimal.Decimal
	for _, p := range v.levels {
		sum = sum.Add(p.Buy.Value()).Add(p.Buy.FeeAt(feePct))
	}
	return sum
}

// Save writes the greeler record only; children save themselves.
func (v *Greeler) Save(ctx context.Context, rw kv.ReadWriter) error {
	v.mu.Lock()
	epochs := make([]*gobs.GreelEpoch, 0, len(v.epochs))
	for _, e := range v.epochs {
		ge := e.GreelEpoch
		ge.PositionIDs = append([]string(nil), e.PositionIDs...)
		ge.LevelLimiterIDs = nil
		if e.LevelLimiterIDs != nil {
			ge.LevelLimiterIDs = make([][]string, len(e.LevelLimiterIDs))
			for i, ids := range e.LevelLimiterIDs {
				ge.LevelLimiterIDs[i] = append([]string(nil), ids...)
			}
		}
		epochs = append(epochs, &ge)
	}
	v.mu.Unlock()

	gv := &gobs.GreelerState{
		V1: &gobs.GreelerStateV1{
			Options:  v.options(),
			Config:   v.cfg,
			Progress: &gobs.GreelProgress{Epochs: epochs},
		},
	}
	key := path.Join(DefaultKeyspace, v.uid)
	if err := kvutil.Set(ctx, rw, key, gv); err != nil {
		return fmt.Errorf("could not save greeler state: %w", err)
	}
	return nil
}

func checkUID(uid string) error {
	fs := strings.Split(uid, "/")
	if _, err := uuid.Parse(fs[0]); err != nil {
		return fmt.Errorf("greeler uid %q doesn't start with an uuid: %w", uid, err)
	}
	return nil
}

// Load rebuilds a greeler from its record alone, the selector included,
// and loads every grid epoch's limiters. Wheel epochs' positions load when
// Run starts, which has the options exchange.
func Load(ctx context.Context, uid string, r kv.Reader) (*Greeler, error) {
	if err := checkUID(uid); err != nil {
		return nil, err
	}
	key := path.Join(DefaultKeyspace, uid)
	gv, err := kvutil.Get[gobs.GreelerState](ctx, r, key)
	if err != nil {
		return nil, fmt.Errorf("could not load greeler state: %w", err)
	}
	if gv.V1 == nil || gv.V1.Config == nil || gv.V1.Progress == nil || len(gv.V1.Progress.Epochs) == 0 {
		return nil, fmt.Errorf("greeler state at %q is incomplete", key)
	}
	v, err := newGreeler(uid, gv.V1.Config)
	if err != nil {
		return nil, err
	}
	for i, ge := range gv.V1.Progress.Epochs {
		e := &epoch{GreelEpoch: *ge}
		switch e.Mode {
		case "grid":
			if len(e.LevelLimiterIDs) != len(v.levels) {
				return nil, fmt.Errorf("greeler epoch %d has %d levels, want %d", i, len(e.LevelLimiterIDs), len(v.levels))
			}
			// Loaded here, not in Run, so a greeler that isn't running still
			// reports its fills.
			e.limiters = make([][]*limiter.Limiter, len(e.LevelLimiterIDs))
			for li, ids := range e.LevelLimiterIDs {
				for _, id := range ids {
					l, err := limiter.Load(ctx, id, r)
					if err != nil {
						return nil, fmt.Errorf("could not load greeler %s limiter %s: %w", uid, id, err)
					}
					e.limiters[li] = append(e.limiters[li], l)
				}
			}
		case "wheel":
			if len(e.PositionIDs) == 0 {
				return nil, fmt.Errorf("greeler wheel epoch %d has no position", i)
			}
			// Read here too, so a greeler that isn't running still accounts
			// for its positions; Run keeps them current.
			for _, id := range e.PositionIDs {
				facts, err := optpos.ReadFacts(ctx, id, r)
				if err != nil {
					return nil, fmt.Errorf("could not read greeler %s position %s: %w", uid, id, err)
				}
				e.facts = append(e.facts, facts)
			}
		default:
			return nil, fmt.Errorf("greeler epoch %d has invalid mode %q", i, e.Mode)
		}
		v.epochs = append(v.epochs, e)
	}
	for opt, val := range gv.V1.Options {
		if _, err := v.SetOption(opt, val); err != nil {
			return nil, fmt.Errorf("could not set greeler option (%s=%q): %w", opt, val, err)
		}
	}
	// Siblings ask for the held contract and the commitment before Run has
	// loaded the position (and even if Run fails first), so read them from
	// the saved records.
	if last := v.epochs[len(v.epochs)-1]; last.Mode == "wheel" {
		held, err := optpos.HeldContractID(ctx, last.positionID(), r)
		if err != nil {
			return nil, fmt.Errorf("could not read greeler %s position %s: %w", uid, last.positionID(), err)
		}
		v.held = held
		optType, err := v.wheelType()
		if err != nil {
			return nil, err
		}
		last.optType = optType
	}
	v.heldKnown = true
	return v, nil
}

// wheelType works out the option the current wheel epoch writes from saved
// records alone: under a put every level is flat, under a call every level
// is full.
func (v *Greeler) wheelType() (string, error) {
	levels, _, err := v.fills(nil)
	if err != nil {
		return "", err
	}
	for _, fs := range levels {
		var h decimal.Decimal
		for _, f := range fs {
			if f.buy {
				h = h.Add(f.sum.BoughtSize)
			} else {
				h = h.Sub(f.sum.SoldSize)
			}
		}
		if !h.IsZero() {
			return "CALL", nil
		}
	}
	return "PUT", nil
}
