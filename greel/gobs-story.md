# Story: `gobs` — serializable state for the greel job tree

Companion to [project.md](project.md). This module defines every struct that
greel persists in the KV store. It is the foundation stage: everything later
(`optlimiter`, `optpos`, `greeler`, `greelladder`) loads and saves only types
defined here.

The guiding principle (project.md, design principle 1) is **derivation over
stored state**: each scenario below names what is persisted and, just as
importantly, what is deliberately *not*. A field earns its place only if it
cannot be re-derived from spot price, limiter fill records, or a position's
own reported outcome.

---

## Scenario walkthrough

### 1. A greeler is born

The ladder (or a subcommand, for standalone use) creates a greeler with its
configuration: exchange, underlying product, its slice of adjacent grid levels
(a buy/sell price pair and size per level, reusing `gobs.Pair`), its zone
parameters (`g`, `f`, `h` as percentages, dwell `d` as a duration), and its
wheel behavior: which `ContractSelector` implementation to use (by
registered name) and the resolved knob values for selection and
re-pricing. (`RollPolicy` joins in v2.)

**Persisted:** all of the above — configuration is static state, set once at
creation. Zone parameters are copied into the greeler (not referenced from the
ladder) so a greeler is fully self-describing and standalone-runnable. The
wheel behavior must be persisted too: the server reloads jobs generically
(`server.Load(ctx, r, uid, typename)`, with only a KV reader), so anything
`Load` needs to rebuild the selector has to come from the record.
Presets only pre-fill knob values at creation; the resolved values are what's
stored, so a restart rebuilds exactly the same behavior even if a preset's
definition changes later. Also seeded here: `Epochs` starts with one entry,
`{Mode: "grid", StartAt: creation time}` — see scenario 3a.

### 2. Grid mode: levels trade through limiters

Each level cycles buy → sell → buy… through successive `limiter.Limiter`
children. A limiter is single-shot, so each cycle step is a new limiter; the
greeler must be able to find every limiter a level has ever owned, because the
level's cycle position and inventory are *derived* by folding over those
limiters' fill records (merged with reported assignment facts, scenario 5).

**Where that list lives moved once already this story** (see scenario 3a):
a level's limiter history is not one flat list spanning the greeler's whole
life — it's scoped per grid epoch, since a level can pass through several
separate grid stints over time, interrupted by wheel excursions. `GridLevels`
holds only the static per-level config (`Pair`); the append-only
limiter history for level *i* during grid epoch *j* is
`Epochs[j].LevelLimiterIDs[i]`. A level's *entire* history, if ever needed,
is the concatenation of that slice across every grid epoch in order.

This is one loop over `Epochs`, not two: the same single pass also derives
assignment history in scenario 5, just picking up different data depending
on each entry's `Mode` — a wheel entry contributes its position's
`Assignment` fact (scenario 5), a grid entry contributes a slice of level
history (here).

**Persisted:** `GridLevels`, static config only (`Pair` per level, reusing
`WallerStateV2.TradePairs`' shape: `[]*Pair`, no wrapper struct needed once
the dynamic field is gone). Per grid epoch, `LevelLimiterIDs [][]string`
— index-aligned with `GridLevels` — append-only, and frozen once that epoch
ends (the next `Epochs` entry starts a fresh, empty one).
**Not persisted:** cycle position, inventory, "bought at" markers — all
derived, same as before.

### 3. The dwell clock ticks toward a mode flip

Spot crosses the far threshold `S·(1±f)` and must stay there for dwell `d`
before the greeler flips to wheel mode (and symmetrically back past the
hysteresis band toward grid mode). The crossing timestamp cannot be derived —
price history is not stored — so it is one of the two pieces of true greeler
state named in the design.

**Persisted:** the pending flip direction and the wall-clock time spot first
crossed the threshold; zeroed whenever spot retreats. These fields live on
`Epochs[last]` — the currently open epoch — not as separate top-level
greeler fields; see scenario 3a for why watching for its own termination is
the current epoch's job, structurally, not the greeler's.
**Mode is recorded, not derived:** `Epochs[last].Mode` *is* the current mode,
because epochs are appended write-ahead — an epoch exists before anything is
created in it (scenario 3a).

### 3a. Mode history: `Epochs`, the record of mode periods and their children

The dwell clock (above) says *when a flip is pending*; nothing so far
records *when a flip actually completed*, or gives an easy way to answer
"how much of this greeler's life has been spent in wheel mode" or "walk its
transitions in order." Reconstructing that from scratch would mean loading
every position and correlating it against every level's limiter timestamps
— exactly the kind of scatter-read the earlier `Events`-vs-position
discussion argued against.

**The fix folds into the same list that already tracked positions.**
`PositionIDs []string` (the flat, greeler-wide list from scenario 4/5)
becomes `Epochs []*GreelEpoch`: each
entry marks one mode period — `Mode` ("grid" | "wheel"), `StartAt`, and, for
wheel periods only, the `PositionID` that covers it. This isn't an addition
alongside `PositionIDs`, it's a replacement that carries strictly more
information: filtering `Epochs` for `Mode == "wheel"` and collecting
`PositionID` reproduces exactly what `PositionIDs` gave before.

(Later, buyback-story.md turned each wheel epoch's single `PositionID` into
its own `PositionIDs` list, so a buy-back can move the epoch on to the next
contract. The discussion below predates that and names the single field.)

- **Time in mode and transition traversal become a single pass:** walk
  `Epochs` once; each entry's duration is the next entry's `StartAt` (or
  `now`, for the last one) minus its own — no `EndAt` field.
- **The real invariant isn't "every field write-once" — it's "closed
  epochs are frozen; only the last (open) epoch may still be written
  to."** `StartAt`, `Mode`, and `PositionID` happen to be write-once
  under that rule, and `LevelLimiterIDs` (below) is monotonic — grows
  only while its epoch is last. The pending-flip clock is the one field
  that doesn't fit either pattern, which is exactly why it belongs
  nested in the epoch rather than floating at the top of the greeler:
  `PendingFlip`/`PendingFlipAt` (scenario 3) has no meaning independent
  of "the epoch that might be about to end" — it's that epoch's own
  bookkeeping for watching its own termination condition, not a
  greeler-wide fact. It resets freely while its epoch is last (spot
  crosses, retreats, crosses again), same as before; once a new epoch
  gets appended, whatever it last held is simply frozen — in effect a
  small piece of history explaining *why* that epoch ended, not just
  when. It's also mode-symmetric in a way `PositionID`/
  `LevelLimiterIDs` aren't: the dwell clock gates flips in both
  directions, so it's meaningful on either kind of epoch, not scoped to
  one `Mode`.
- **The greeler is born already inside a grid epoch** (scenario 1) — seeded
  at creation with one `{Mode: "grid", StartAt: creation time}` entry, so
  `Epochs` is never empty and "current mode" is always `Epochs[last].Mode`
  by construction, no special-casing an empty list.
- **Write-ahead: an epoch is appended before anything is created in it
  (revised after design review).** An earlier draft treated `Epochs` as a
  journal appended *after* a transition was real. That's safe for
  observations but not for creations: if a child places an order before
  its reference is saved, a crash in between leaves an orphaned order at
  the broker, and restart creates a duplicate — for a wheel flip, a second
  short contract against the same collateral (levels still look all-cash,
  since an option doesn't move stock). So `Epochs` is authoritative for
  which children exist, and every child is named in persisted state
  before it can act. Child UIDs are deterministic (derived from the
  greeler UID, epoch index, level index, and sequence), the same way
  `Looper.addNewBuy` builds `path.Join(uid, "buy-%06d")` and saves before
  running:
  - **grid → wheel:** in one transaction, append the wheel epoch naming
    the position's UID and save the empty position record; *then* open
    the position.
  - **wheel → grid:** the position is already terminal (its outcome is
    persisted on its own record, scenario 5); append the grid epoch;
    *then* create limiters in it, each limiter's UID appended to
    `LevelLimiterIDs` and saved before it runs.

  `Epochs[last].Mode` is therefore the current mode. Position termination
  stays a single-record write (scenario 5); the grid epoch is appended by
  the greeler afterwards, and nothing is created in the new epoch until it
  exists.
- **Grid epochs are self-contained the same way wheel epochs are.** A wheel
  epoch's `PositionID` points at everything that happened during it; a grid
  epoch's `LevelLimiterIDs` does the same job for the levels — each grid
  entry owns its own per-level limiter lists directly (index-aligned with
  `GridLevels`), appended fresh when the epoch begins and frozen when it
  ends. Nothing is copied: a limiter UID is recorded in exactly the one
  grid epoch it was created during, never duplicated into a separate flat
  per-level list. `GridLevels` itself shrinks to pure static config (`Pair`
  only) as a result — see scenario 2.

### 4. Wheel mode: a written-option position opens

After qualification, the greeler opens an `optpos.Position` (CSP or CC). In
v1 the position opens with a sell-to-open and holds until the broker
settles it; closes and rolls are v2 (optpos-story).

**`Legs` in v1 is a list of sell-to-open attempts.** Each attempt is one
`optlimiter.OptLimiter` — one order intent that re-prices toward the
market until it fills (optlimiter-story). An attempt can end with zero
fills: stopped because the contract was re-selected at a session start, or
because the greeler abandoned the position (optpos-story scenarios 2–3).
So `Legs` holds any number of zero-fill attempts and at most one that
filled — always the last. The fold skips zero-fill attempts.

- **Assigned or expired positions have no closing leg**: both are things
  that happen *to* the position, reported by the broker (no exchange
  mutation on our side), so the terminal outcome is recorded separately
  (scenario 5), not as a leg.
- **The top-level `Contract` field is a cache** of the current attempt's
  contract; the authoritative contract for each attempt is that attempt's
  own `optlimiter` record.
- **`Legs` is `[]string` of optlimiter UIDs**, no separate leg struct —
  everything about an attempt lives on its own record.

**v2: closes and rolls.** The leg chain becomes
`sell-to-open roll* (buy-to-close)?`, counting only legs that filled. A
roll is **one atomic broker order** — one order ID, one net
credit-or-debit fill — closing the old contract and opening the new one
together (E*TRADE submits rolls as a single multi-leg order). Modeling it as
two legs would claim a state that can't occur (old closed, new not yet
open) and need a pairing rule; as one leg with `Intent = "roll"` and a
`PriorContractID`, walking `Legs` needs no lookahead, and a position never
has zero live contracts mid-roll. It needs an exchange primitive for a
two-contract order, removed from `exchange/api.go` until v2
(optlimiter-story v2 notes).

**Persisted:**
- On the greeler: a wheel entry in `Epochs` (scenario 3a) carrying the
  position's UID (the last wheel epoch's position may be open; all earlier
  ones are terminal).
- Per position: a cached snapshot of the current contract, the ordered
  `Legs []string` (optlimiter UIDs), terminal outcome + timestamp, and (for
  assignment) the fact of what happened — see scenario 5.
- Per optlimiter (own record, own keyspace — see below): contract identity
  and size, the premium floor, re-price parameters, client-ID state, and
  every broker order it placed.

**Not persisted:** collected premium, position P&L — derived from the legs'
fill records. Put-vs-call side — derived from the contract.

### 5. Assignment lands (the crux)

Reframed from the first draft: **the position was handed collateral
responsibility when it opened** (a CSP is backed by the levels' cash, a CC
by the levels' stock, per design principle 3 — the greeler still *owns* that
collateral, but the position is the one thing watching what happens to it),
**so the position is the one that reports back what happened to it.** This
is exactly project.md's own phrase for a terminal fact — "assigned: +100
shares at strike K" — taken literally: that whole clause, shares and strike
included, is the position's outcome, not a separate record correlated to it
from outside.

The position itself — driven by its greeler — asks the broker how its
contract stands (optpos-story), and applies an assignment in **one KV
transaction, touching one record — the position's own**: set
`Outcome = "assigned"` plus the fact (shares delta, strike, and a key for
audit/idempotency). The greeler's own tree is the only writer of that
record — nothing outside it (not the ladder) writes positions. `Outcome`
starting empty and ending non-empty *is* the idempotency guard — a repeated
detection finds it already set and no-ops.

**Expiry is recorded the same way, from broker truth only (revised after
design review).** In-the-money contracts are assigned *at* expiry and the
broker reports it the next day, so the calendar can't distinguish "expired
worthless" from "assigned at expiry". Past `Contract.Expiry`, with no broker
report yet, the position is *settling*: `Outcome` stays empty. Settling is
derived (`Outcome == ""` and now past `Expiry`), not a stored state.
`"expired"` is written only on an explicit broker expiration record.

Nothing else is patched; the greeler's posture is derived, next
iteration, by walking `Epochs`' wheel entries and folding over whichever
referenced positions report `Outcome == "assigned"` — the same "parent
holds an ordered UID list, child holds the facts" shape already used for
grid epochs' `LevelLimiterIDs` and `OptPositionStateV1.Legs` above, now
applied consistently a third time. No greeler-level event log is needed at all:
there is nothing left for it to hold that the position doesn't already own.

**Persisted (on `OptPositionStateV1`, alongside `Outcome`/`OutcomeAt`):** an
`Assignment` fact, present only when `Outcome == "assigned"` — a key
(broker transaction ID, or a deterministic synthetic key from contract ID +
expiry, for audit and idempotency), the share delta (+100 for a CSP
assignment, -100 for a CC assignment), and the strike price.
**Not persisted:** any resulting inventory/cash adjustment, and no separate
greeler-owned copy of the fact. The position's report *is* the adjustment;
the greeler's fold applies it fresh every iteration by reading it off
`Epochs`.

### 5a. Sequencing: `Legs` freezes when `Outcome` is set

With the fact living on the position itself, sequencing is simpler than the
first draft's two-record version: there is exactly one append-only sequence
per position (`Legs`), and one terminal marker (`Outcome`/`OutcomeAt`/
`Assignment`) on that same record — no second sequence to correlate against.

- **`Legs` is a strict, single-threaded chain.** Attempts are sequential,
  never concurrent: a new attempt starts only after the previous one is
  stopped and its live order confirmed cancelled. So a position has at
  most one live contract at any time — the one named by its most recent
  leg. (In v2, atomic rolls keep this true across a roll too.)
- **`Legs` freezes once `Outcome` is set.** Whether termination is an
  assignment (`Outcome` and `Assignment` set together), an expiry, or
  `unfilled` (`Outcome` set alone), no further legs are ever appended
  afterward — enforced operationally by `optpos` (a terminal position
  places no more orders), not by the schema. This is what makes "the
  position's current contract" and "the contract the terminal fact is
  about" provably the same contract: whichever contract `Legs`' last entry
  names when `Outcome` gets set.
- **The greeler never needs to ask "when."** Because the fact lives with
  the chain it terminates, on the same record, in the same transaction,
  there's no cross-record ordering question left to answer — unlike the
  first draft, where an event on a different record (the greeler) needed an
  explicit argument for why it always came after the position's last leg.

### 6. Crash and restart

Restart loads the greeler record, rebuilds its selector from the persisted
config (scenario 1), reads the current mode from `Epochs[last]`,
re-derives per-level posture, and resumes children by UID — every child was
named before it could act (scenario 3a), so none can be orphaned. Nothing in
any struct is a "phase pointer" that a missed fill or assignment could
invalidate.

### 7. The ladder above

`GreelLadder` is a thin spawner/aggregator (as `Waller` is to `Looper`):
it persists its children's UIDs and its own configuration. Risk-gate and
budget plumbing details are deferred to the `greelladder` story; the struct
here reserves only the obvious fields.

---

## Proposed structs

Follows house style: version-wrapped (`XState { V1 *XStateV1 }`),
`decimal.Decimal` for money/size, `Options map[string]string` on job states
(greeler, ladder) for `SetOption` support. Every `XStateV1` splits into
`Config` (everything fixed at creation; `Load` rebuilds the object from it)
and `Progress` (everything trading writes), with `Options` alone at top
level (decisions #15–#18). A state with nothing yet that trading writes
still carries an empty `Progress` struct, so every state has the same
shape and later fields land there without a layout change. No `Upgrade()` methods yet: each
loader calls `Upgrade()` explicitly to patch older records, and a V1 has
nothing older to patch — it's added with the first V2. Implemented one file
per owning package, the `gobs` convention (`limiter.go`, `looper.go`, ...):
`gobs/optlimiter.go`, `gobs/optpos.go`, `gobs/greeler.go`,
`gobs/greelladder.go`, each helper type (`AssignmentFact`, `WheelKnobs`,
`GreelEpoch`) beside the state that uses it. Field comments there are
terse; the rationale stays here.

```go
// Copyright (c) 2026 Deepak Vankadaru

package gobs

import (
    "time"

    "github.com/shopspring/decimal"
)

// OptLimiterState persists one option order intent: an optlimiter
// state machine that places a broker order and re-prices it until filled
// (optlimiter-story). In v1 every intent is a sell-to-open. Lives in
// "/optlimiters/"; the limiter package is not involved.
type OptLimiterState struct {
    V1 *OptLimiterStateV1
}

type OptLimiterStateV1 struct {
    Config   *OptLimiterConfig
    Progress *OptLimiterProgress
}

// OptLimiterConfig is fixed at creation; Load rebuilds the order intent
// from it plus Progress.
type OptLimiterConfig struct {
    AccountName  string
    ExchangeName string
    ContractID   string

    // ContractSize is shares per contract (typically 100), carried for
    // callers that account in dollars; never applied inside optlimiter.
    ContractSize decimal.Decimal
    NumContracts decimal.Decimal

    // MinPremium is the per-share floor the order is never re-priced
    // below (from the contract selector).
    MinPremium decimal.Decimal

    // RepriceStep (fraction of the spread per step) and RepriceInterval
    // are copied from the greeler's WheelKnobs at creation, so a resumed
    // order behaves the same.
    RepriceStep     decimal.Decimal
    RepriceInterval time.Duration

    // ClientIDSeed drives idgen with ClientIDOffset below.
    ClientIDSeed string

    // v2 adds Intent ("open" | "close" | "roll") and PriorContractID; a
    // v1 record decodes with both empty, meaning "open".
}

// OptLimiterProgress is everything trading writes.
type OptLimiterProgress struct {
    // ClientIDOffset is saved ahead of each broker order, so every client
    // ID below it was possibly placed; on resume, any not in Orders is
    // looked up with OptionsAccount.GetOptionsOrderByClientID
    // (optlimiter-story scenario 4).
    ClientIDOffset uint64

    // Orders holds every broker order this intent placed, by server
    // order ID. At most one is ever live.
    Orders map[string]*Order

    // LookupOffset and Absent keep recovery's progress across restarts:
    // every ID below LookupOffset is in Orders or settled absent, and
    // Absent holds the IDs above it the broker hasn't listed, with when
    // their placement failed or was first missed (optlimiter-story
    // scenario 4).
    LookupOffset uint64
    Absent       map[string]*OptAbsence
}

// OptPositionState persists one written-option position from open to its
// single terminal outcome. Lives in "/optpositions/".
type OptPositionState struct {
    V1 *OptPositionStateV1
}

type OptPositionStateV1 struct {
    // No Options field: SetOption is for jobs, and a position is a
    // component.
    Config   *OptPositionConfig
    Progress *OptPositionProgress
}

// OptPositionConfig is fixed at creation: the greeler saves it, with an
// empty Progress, under the wheel epoch before Open runs (scenario 4).
// The selector and re-price knobs are not here: the owning greeler
// passes them to optpos.Load from its own Config.
type OptPositionConfig struct {
    AccountName  string
    ExchangeName string
    Underlying   string
}

// OptPositionProgress is everything trading writes: the current
// contract, the attempts, and the terminal fact.
type OptPositionProgress struct {
    // Contract is a cache of the current attempt's contract, not a second
    // source of truth — the authoritative contract for any leg is that
    // leg's own optlimiter record. Pricing fields are point-in-time and
    // not authoritative.
    Contract *OptionContract

    // Legs is the append-only, ordered list of optlimiter UIDs. In v1,
    // sell-to-open attempts: any number that ended with zero fills, and
    // at most one that filled — always the last (scenario 4). Contract
    // and fill data for each live on its own OptLimiterState record.
    Legs []string

    // Outcome is empty while open, and while settling (past
    // Contract.Expiry, before the broker reports how it ended —
    // scenario 5). Exactly one of "expired" | "assigned" | "closed" |
    // "unfilled" once terminal: "expired"/"assigned"/"closed" only from
    // broker truth, "unfilled" when the greeler abandons a position whose
    // opening order never filled. "closed" carries a CloseFact
    // (buyback-story.md).
    Outcome   string
    OutcomeAt time.Time

    // Assignment is set iff Outcome == "assigned" — the position's own
    // report of what happened to the collateral it was holding.
    // Setting Outcome and Assignment together, in one transaction on
    // this record, is the whole "apply" step; Outcome starting empty
    // and ending non-empty is the idempotency guard, so no separate
    // greeler-level event log is needed.
    Assignment *AssignmentFact
}

type AssignmentFact struct {
    // Key is the audit/idempotency key: the broker transaction ID, or
    // a deterministic synthetic key (contract ID + expiry).
    Key string

    // Shares is the stock delta (+100 for a CSP assignment, -100 for a
    // CC assignment); Price is the strike it happened at.
    Shares decimal.Decimal
    Price  decimal.Decimal
}

// GreelerState persists one greeler: static Config, and Progress (the dwell
// clock and Epochs: mode-transition journal + position UIDs). Everything
// else — including assignment history — is derived by walking Epochs and
// reading each referenced position's own outcome. Lives in "/greelers/".
type GreelerState struct {
    V1 *GreelerStateV1
}

type GreelerStateV1 struct {
    // Options is runtime-mutable via SetOption/freeze but never written
    // by trading, so it belongs to neither Config nor Progress.
    Options map[string]string

    Config   *GreelConfig
    Progress *GreelProgress
}

// GreelConfig is static after creation. Load rebuilds the greeler,
// including its ContractSelector, from this alone (scenario 1).
type GreelConfig struct {
    ProductID    string
    AccountName  string
    ExchangeName string

    // GridLevels are the adjacent grid levels this greeler owns; sizes
    // sum to >= 100 shares (one contract). Purely config, no dynamic
    // field, so no wrapper struct is needed (mirrors
    // WallerStateV2.TradePairs). Grid-defined, but also read by wheel
    // mode: optpos anchors CSP/CC strikes to these same levels
    // (project.md: "strike is largely anchored to the greeler's
    // levels"). Per-level trading history lives inside whichever grid
    // Epoch it happened in, not here — see below.
    GridLevels []*Pair

    // Zone geometry, percentages of spot (project.md): grid half-width,
    // far threshold, hysteresis; dwell is the threshold *duration* the
    // clock in Epochs compares against. Static config, unlike the
    // clock itself, which is why it stays here rather than moving into
    // Epochs alongside PendingFlip/PendingFlipAt.
    GridPct       decimal.Decimal
    FarPct        decimal.Decimal
    HysteresisPct decimal.Decimal
    DwellTime     time.Duration

    // ContractSelector names the compiled-in implementation (project.md:
    // "registered by name"); empty means the default. With WheelKnobs,
    // this is everything Load needs to rebuild it — the server's generic
    // job loader can't inject it (scenario 1). v2 adds a RollPolicy name.
    ContractSelector string
    WheelKnobs       *WheelKnobs
}

// GreelProgress is everything trading writes: the one dynamic field.
// Posture, inventory, and assignment history are derived, not stored;
// the dwell clock and the record of every child live in Epochs
// (scenario 3a).
type GreelProgress struct {
    // Epochs is the append-only list of mode periods, seeded at creation
    // with one {Mode: "grid", StartAt: creation time} entry (scenario 3a)
    // so it is never empty. Filtering for Mode == "wheel" and collecting
    // PositionID gives the position history; StartAt gives transition
    // timing. Each grid entry also owns that stint's per-level limiter
    // history (LevelLimiterIDs) — the only place that history is
    // recorded; GridLevels above holds config only. Appended write-ahead
    // (scenario 3a): authoritative for which children exist, and
    // Epochs[last].Mode is the current mode.
    Epochs []*GreelEpoch
}

// WheelKnobs are the resolved Layer-1 knob values (project.md contract
// selection) the greeler's ContractSelector is built from, plus the
// re-price parameters each opening attempt uses. Presets only pre-fill
// these at creation.
type WheelKnobs struct {
    // Contract selection.
    TargetDelta     decimal.Decimal
    MinDTE, MaxDTE  int
    MinPremiumYield decimal.Decimal
    MinOpenInterest decimal.Decimal
    MaxSpreadPct    decimal.Decimal

    // Re-pricing (optlimiter-story scenario 2): defaults 0.20 of the
    // spread per step, every 2 minutes.
    RepriceStep     decimal.Decimal
    RepriceInterval time.Duration

    // v2 adds roll-dte, profit-take-pct, loss-close-multiple.
}

type GreelEpoch struct {
    // Mode is "grid" | "wheel".
    Mode string

    // StartAt is when this epoch began. No EndAt: an epoch's duration
    // is the next epoch's StartAt (or now, for the last one) minus its
    // own. Write-once — unlike PositionIDs, PendingFlip/PendingFlipAt
    // and LevelLimiterIDs, which mutate while this is the last (open)
    // epoch and freeze once it isn't (scenario 3a: the
    // real invariant is "closed epochs are frozen," not "every field
    // write-once").
    StartAt time.Time

    // PositionIDs is set iff Mode == "wheel": the epoch's positions in
    // order, one contract each, named <greeler>/epoch-%06d/pos-%03d.
    // Every one but the last ended "closed" — a buy-back moves the epoch
    // on to its next position (buyback-story.md). Empty for "grid"
    // epochs.
    PositionIDs []string

    // PendingFlip/PendingFlipAt track a not-yet-committed transition
    // attempt: which flip direction ("wheel-put" | "wheel-call" |
    // "grid") spot is dwelling toward, and when it first crossed the
    // triggering threshold. Meaningful, and mutable, only while this
    // is the last epoch — zeroed whenever spot retreats before
    // DwellTime elapses, re-armed on the next crossing. Meaningful on
    // either Mode, unlike PositionID/LevelLimiterIDs: the dwell clock
    // gates flips in both directions. Once a new epoch is appended,
    // whatever these last held is frozen — a record of what finally
    // triggered this epoch's own termination.
    PendingFlip   string
    PendingFlipAt time.Time

    // LevelLimiterIDs is set iff Mode == "grid": LevelLimiterIDs[i] is
    // this epoch's append-only limiter history for GridLevels[i], index-
    // aligned with GridLevels. Seeded as one empty slice per level when
    // the epoch begins (nil is fine — append handles a nil slice) and
    // frozen once the epoch ends; nothing is ever copied out of it, so
    // a limiter UID exists in exactly one place: the one epoch it was
    // created during. Empty for "wheel" epochs — no level ever gets a
    // new limiter while an option position is open (project.md: "all
    // stock limiters are dark").
    LevelLimiterIDs [][]string
}

// GreelLadderState persists the ladder job: configuration plus child
// greeler UIDs. Lives in "/greelladders/".
type GreelLadderState struct {
    V1 *GreelLadderStateV1
}

type GreelLadderStateV1 struct {
    Options map[string]string

    Config   *GreelLadderConfig
    Progress *GreelLadderProgress
}

// GreelLadderConfig is fixed at creation. GreelerIDs is set once, when
// New spawns one greeler per band (as WallerStateV2.LooperIDs); each
// greeler's dynamic state lives on its own record.
type GreelLadderConfig struct {
    ProductID    string
    AccountName  string
    ExchangeName string

    GreelerIDs []string
}

// GreelLadderProgress is everything trading writes, which for now is
// nothing: sibling-exclusion claims are in memory and reconciliation only
// alerts (greelladder-story scenarios 2–3). Kept, empty, so the ladder has
// the same Config/Progress shape as every other state; risk-gate state,
// if the gates need any, would be its first field.
type GreelLadderProgress struct{}
```

### Registration and keyspaces

- `gobs.NewByTypename` gains cases for `OptLimiterState`,
  `OptPositionState`, `GreelerState`, `GreelLadderState`.
- Keyspaces: `/optlimiters/`, `/optpositions/`, `/greelers/`,
  `/greelladders/` (constants live in their owning packages, mirroring
  `limiter.DefaultKeyspace`).
- No change to the `limiter` package. An earlier draft wrapped
  `limiter.Limiter` inside each `OptLimiter` and needed a keyspace override
  to keep its records out of `/limiters/`; the option order state machine
  (decision #12) stores everything on its own record, so nothing under
  `/limiters/` and no `limiter` background task ever sees an option order.

### Deliberately absent (derived, per design principle 1)

- A separate "current mode" flag — `Epochs[last].Mode` is the mode
  (scenario 3a).
- A stored "settling" state — it's derived: `Outcome == ""` and now past
  `Contract.Expiry` (scenario 5).
- An `EndAt` on `GreelEpoch` — computed at read time from the next entry's
  `StartAt` (or now), so closed epochs are never touched again.
- A flat, top-level `LimiterIDs` per level spanning the greeler's whole
  life — it would duplicate exactly what each grid epoch's
  `LevelLimiterIDs` already records; a level's full history is the
  concatenation across grid epochs, not a separately maintained copy.
- Per-level cycle position, inventory or cash ledger, contribution lists.
- Collected premium / P&L aggregates (derived from limiter and optlimiter
  fills; see decision #3).
- Collateral ownership itself stays with the greeler (design principle 3);
  only the *report* of what happened to it lives on the position.
- A greeler-level event log — the position's own `Outcome`/`Assignment`
  already is the single source; a copy on the greeler would just be a
  second place the same fact could disagree with itself.
- A leg-level pointer alongside `Assignment` — the live leg is always
  `Legs`' last entry when `Outcome` gets set (scenario 5a), so naming it
  again would be redundant.
- (v2) Separate open/close pairing per roll — `Intent == "roll"` on one
  leg *is* the pairing; no matching logic needed.

---

## Decisions made at this checkpoint

1. **Reference the wrapped limiter, don't embed it — decided, then
   superseded by decision #12** (`optlimiter` no longer wraps a
   `limiter.Limiter` at all). Kept for history.

   | | Embed (`*LimiterStateV2` field, first draft) | Reference (`LimiterID string`, decided) |
   |---|---|---|
   | Record shape | One `/optlimiters/<uid>` record holds everything | Two records, same keyspace: `OptLimiterStateV1` + the limiter's own `LimiterState` |
   | Save/Load logic | `optlimiter` must duplicate `limiter.Limiter`'s ~90 lines of encode/decode: order-map compaction, gob round-trip, idgen seed/offset handling — and keep that copy in sync by hand as `limiter.go` evolves | `optlimiter.OptLimiter` holds a real `*limiter.Limiter` and calls its unmodified `Save`/`Load` — zero duplicated logic |
   | Matches codebase idiom? | No — nothing else here embeds a child's state struct | Yes — this is exactly how `Looper.Save` persists its buy/sell limiters (`looper/looper.go:291-308`): each child does `child.Save(ctx, rw)` into its own key, the parent stores only the child's UID, and both writes land in the same transaction (the same `rw`) so it's atomic without merging records |
   | Satisfies the `/optlimiters/` keyspace-isolation goal (project.md leak mitigation)? | Yes, trivially — there's only one record and it's already under `/optlimiters/` | Not for free — `limiter.Save`/`Load` hardcode `/limiters/` today, so isolation requires the small keyspace-override change described above |
   | Cost of the fix | None needed | One additive option on `limiter.New`/`Save`/`Load` plus one line in `cleanUID`; every existing caller (`Looper`, `Waller`, standalone limiters) is unaffected since the default keyspace is unchanged |

   **Why reference wins:** the only thing embedding buys you is skipping that
   one small `limiter` package change — everything else favors reference.
   Duplicating Save/Load is real, ongoing risk (the two copies drift the
   next time someone touches order-map compaction or the idgen scheme),
   and it breaks the one-component-one-owner-of-its-own-persistence pattern
   every other job/component in this codebase follows. The keyspace override
   is small, backward-compatible, and mirrors work `cleanUID` already does
   for `/wallers/`, `/limiters/`, `/loopers/`.

2. **The assignment fact lives on the position, not a separate greeler-level
   log — revised from the first draft, which had a `GreelEvent` type on
   `GreelerStateV1`.**

   | | `GreelEvent` on the greeler (first draft) | `Assignment` on the position (decided) |
   |---|---|---|
   | Who reports the fact? | The greeler, correlated to a position via `PositionID` | The position itself — matches project.md's own phrasing, "it only reports terminal facts ('assigned: +100 shares at strike K')," taken literally |
   | Records touched to apply | Two: append to the greeler's `Events`, *and* set `OptPositionState.Outcome` so the position knows it's terminal | One: set `Outcome` + `Assignment` on the position |
   | Redundancy | `Outcome` and the matching `Events` entry both claim to record the same terminal fact — a partial write between the two leaves them disagreeing | None — one fact, one record |
   | Idempotency mechanism | A `Key` field compared against past log entries | `Outcome` empty → non-empty is itself the guard; no comparison needed |
   | Consistency with decision #3 below ("No ledger module") | A `GreelEvent` log, even scoped to assignments only, is still a small ledger — a second place a position's terminal fact is recorded | Keeps one source of truth per fact, the same principle that eliminated the portfolio ledger |
   | Fold shape | Greeler fold reads its own `Events` slice directly | Greeler fold walks `Epochs`' wheel entries and reads each position's `Outcome`/`Assignment` — the same "parent holds UID list, child holds facts" shape already used for grid epochs' `LevelLimiterIDs` and `Legs`, now used consistently everywhere |

   **Why the position wins:** project.md already frames assignment as
   something the position reports, not something recorded about it from
   outside — the first draft split that single sentence into two records
   (a bare `Outcome` string on the position, a richer fact on the greeler)
   for no reason that survives scrutiny. Collapsing them back into one
   record removes a redundant write, a redundant idempotency mechanism, and
   a small ledger the design's own decision-log #3 argues against keeping.
   The greeler still *owns* the portfolio the fact describes (principle 3
   is unchanged) — it just no longer needs its own copy of the fact to
   prove it.

3. **`LifetimeSummary` — deferred, confirmed.** Omitted from `GreelerStateV1`
   for now. `gobs.Summary` is stock-centric and premium/assignment cost
   basis don't fit it; the accounting model extension is picked up in the
   `greeler`/`greelladder` stories (project.md open item 2) once the shape
   of what needs summarizing is concrete.
4. **Ladder configuration.** Whether the ladder persists band-generation
   parameters (for re-centering proposals) or only its children is deferred
   to the `greelladder` story; `GreelLadderStateV1` reserves only the
   obvious fields.
5. **`PositionIDs` replaced by `Epochs` — decided.** Raised as: the flat
   position list gives no cheap way to see how much time a greeler has
   spent in each mode, or to walk its transitions in order, without
   reconstructing that from every position's and every level's own
   timestamps.

   | | `PositionIDs []string` (superseded) | `Epochs []*GreelEpoch` (decided) |
   |---|---|---|
   | What it records | Wheel periods only (position UIDs, in order) | Every mode period, grid and wheel, with `StartAt` |
   | Time-in-mode / transition traversal | Not derivable without loading every position and correlating against level limiter timestamps | Single pass over one list |
   | Reproduces the old list? | — | Yes exactly: filter `Mode == "wheel"`, collect `PositionID` |
   | Authority for current mode | N/A — mode was derived from spot + children | `Epochs[last].Mode` — authoritative, since epochs are appended write-ahead (decision #9) |
   | Transactional cost of appending | One record (the greeler), on flip | Same — one record, one append, on the greeler's own record; not atomic with the position's terminal write |

   **Why it's a strict upgrade, not just an addition:** `Epochs` carries
   everything `PositionIDs` did (as a filter) plus transition timing, at no
   extra transactional cost. (This decision originally framed `Epochs` as a
   best-effort journal appended after the fact; decision #9 replaced that
   with write-ahead.)

6. **Per-level limiter history moves into grid epochs, not a top-level
   `GreelLevel.LimiterIDs` — decided.** Raised as: if a wheel epoch is
   self-contained (its `PositionID` points at everything that happened
   during it), shouldn't a grid epoch be too, instead of pointing at a
   separate flat structure?

   | | Flat `GridLevels[i].LimiterIDs`, offset markers into it (first counter-proposal) | `Epochs[j].LevelLimiterIDs[i]`, owned by the epoch (decided) |
   |---|---|---|
   | Where a limiter UID is recorded | Once, in a top-level list; a grid epoch's slice of it is computed via a boundary index | Once, directly inside the one grid epoch that created it — nothing to slice |
   | New field needed | `LevelOffsets []int` per grid epoch, plus care that offsets only ever grow | None — appending is just `append` on the current epoch's own slice |
   | Self-containment, matching wheel epochs | Partial — still requires reaching into a second structure and computing a range | Full — a grid epoch's `LevelLimiterIDs` *is* the complete record of that stint, same shape as a wheel epoch's `PositionID` |
   | `GridLevels` after the change | Still holds `Pair` + a growing `LimiterIDs` | Shrinks to config only (`[]*Pair`, no wrapper struct — mirrors `WallerStateV2.TradePairs`) |
   | A level's full lifetime history, if ever needed | Already flat: `GridLevels[i].LimiterIDs` | Concatenate `LevelLimiterIDs[i]` across every grid epoch in order — one extra loop level, same walk over `Epochs` the assignment fold (scenario 5) already performs |

   **Why owned-by-the-epoch wins:** it's strictly simpler (no offset
   bookkeeping, no invariant to maintain about offsets being monotonic) and
   makes the two `Epochs` kinds symmetric — the whole reason `Epochs` was
   introduced was to make "what happened in each period" a single, natural
   read; leaving grid periods needing a second structure and a range
   computation would have only half-delivered that.

7. **Field named `GridLevels`, not `Levels` or `GridPairs` — decided.**
   Raised as: wheel mode also reads this field (`optpos` anchors CSP/CC
   strikes to it), so does a `Grid` prefix misdescribe it as grid-only?

   | | `Levels` (bare) | `GridPairs` | `GridLevels` (decided) |
   |---|---|---|
   | Matches domain vocabulary already used throughout both docs ("adjacent grid levels," per-level sizing, zone-threshold language) | Yes, but drops the origin | No — names the field after its storage type (`Pair`) instead of its role | Yes, and states the origin |
   | Accurate about wheel mode's read of it | Implies mode-neutral, which overstates it | Same problem as `Levels` | Accurate — these are grid levels wheel mode borrows to anchor strikes against, not a mode-neutral concept either side owns equally |

   **Why `GridLevels` wins:** wheel mode doesn't have its own notion of
   levels — it constrains strike selection using the grid's pre-existing
   geometry, the same way a warehouse's inventory list doesn't get renamed
   for being read by a second department. `GridLevels` names what the
   field fundamentally is (project.md's own first-mention phrase, "adjacent
   grid levels") without needing the doc comment to carry that nuance
   alone; the comment adds the one line about wheel mode's read of it, but
   the name itself is honest even without it.

8. **`PendingFlip`/`PendingFlipAt` move into `GreelEpoch`, out of
   `GreelerStateV1` — decided, reversing my first placement.** Raised as:
   isn't watching for its own termination and triggering the next epoch
   the current epoch's job, not the greeler's?

   | | Top-level greeler fields (first draft) | Nested in `GreelEpoch` (decided) |
   |---|---|---|
   | What the field means without context | Nothing — only meaningful relative to whichever epoch is currently last, but that relationship is positional, not structural | Explicit: it's this epoch's own bookkeeping for its own possible termination |
   | Fits "every `GreelEpoch` field is write-once"? | N/A — not on `GreelEpoch` at all, which was exactly the objection that kept it out at first | No — and that objection was too strict. The real invariant is "closed epochs are frozen, only the last is writable," which `LevelLimiterIDs` (monotonic) already didn't satisfy as literal write-once either |
   | Mode-scoped like `PositionID`/`LevelLimiterIDs`? | N/A | No — meaningful on either `Mode`, since the dwell clock gates flips in both directions; the one field on `GreelEpoch` that isn't mode-exclusive |
   | What happens to it once the epoch closes | N/A (lived elsewhere, got overwritten for the next attempt regardless of which epoch was "current") | Frozen — incidentally becomes a small audit trail: whatever it held is *why* that epoch ended |

   **Why nested wins:** my first-draft objection — that `GreelEpoch`'s
   fields are all write-once so a resettable field doesn't fit — proved to
   be the wrong invariant, not a real conflict. Once restated as "closed
   epochs are frozen, only the last is live," the pending clock fits
   exactly like `LevelLimiterIDs` does: mutable while current, frozen on
   close. Leaving it at the top of the greeler only worked by implicit
   position (it always happened to describe "whatever's last in `Epochs`")
   instead of saying so structurally — the same gap `GridLevels`'
   `LevelLimiterIDs` closed for grid-mode history, now closed for the
   dwell clock too.

9. **Epochs are appended write-ahead, with deterministic child UIDs —
   decided after design review.** Supersedes the "journal appended after
   the transition is real" framing. Recording a child after it has placed
   an order lets a crash orphan the order and restart duplicate it (a
   second short contract, for a wheel flip). Every child is now named in
   persisted state before it can act — the pattern `Looper.addNewBuy`
   already follows — and `Epochs[last].Mode` is the current mode
   (scenario 3a).
10. **A written contract's outcome comes only from broker truth; settling is
    derived — decided after design review.** The calendar can't tell
    "expired worthless" from "assigned at expiry", and an earlier design
    that wrote `"expired"` at the calendar deadline would have made a later
    assignment report a no-op against the idempotency guard — losing the
    assignment. Past `Expiry` the position is settling (`Outcome` empty)
    until the broker reports; the greeler's own tree is the only writer of
    the position record (scenario 5).
11. **Selector name and resolved knob values persisted in
    `GreelerStateV1` — decided after design review.** `server.Load` has
    only a KV reader, so the greeler must rebuild its `ContractSelector`
    from its own record; the options exchange comes from `rt.Account` at
    `Run` time (scenario 1). (`RollPolicy` and its name are v2.)
12. **`OptLimiterStateV1` is the record of an option order state machine,
    not a wrapped `limiter.Limiter` — decided.** It stores its own orders,
    `idgen` seed/offset (offset saved ahead of each order), premium floor,
    and re-price parameters (optlimiter-story). Supersedes decision #1 and
    the `limiter` keyspace override.
13. **v1 holds positions to settlement; closes and rolls are v2 —
    decided.** v2-only fields (`Intent`, `PriorContractID`, the
    `RollPolicy` name, the roll/close knobs) are left out of the v1
    structs; added later, they decode as zero values from v1 records.
14. **`Legs` keeps zero-fill attempts; new outcome `"unfilled"` —
    decided.** A position whose opening order never fills ends `unfilled`
    when the greeler abandons it (optpos-story scenario 3); the fold skips
    zero-fill attempts (scenario 4).
15. **`GreelerStateV1` splits into `Config *GreelConfig` and `Progress
    *GreelProgress` — decided.** Config is everything fixed at creation
    (product, exchange, `GridLevels`, zone geometry, `DwellTime`, selector
    name, `WheelKnobs`); Progress is everything trading writes (`Epochs`).
    `Options` stays top level: mutable via SetOption but never written by
    trading. `PendingFlip`/`PendingFlipAt` stay in `GreelEpoch` (decision
    #8). `GreelProgress` was chosen over `GreelState` (too close to
    `GreelerState`) and `GreelRuntime` (reads as in-memory).
16. **`OptLimiterStateV1` splits into `Config *OptLimiterConfig` and
    `Progress *OptLimiterProgress` — decided**, the same way as decision
    #15. Config is everything fixed at creation (exchange, contract,
    contract size and count, `MinPremium`, re-price parameters,
    `ClientIDSeed`); Progress is everything trading writes
    (`ClientIDOffset`, `Orders`).
17. **`OptPositionStateV1` splits into `Config *OptPositionConfig` and
    `Progress *OptPositionProgress` — decided**, the same way as
    decisions #15–#16. Config is `AccountName`, `ExchangeName` and
    `Underlying`;
    Progress is the `Contract` cache, `Legs`, `Outcome`/`OutcomeAt` and
    `Assignment`. No `Options` (a position is a component). The selector
    and `WheelKnobs` stay on the greeler's Config, passed to
    `optpos.Load`, not copied here.
18. **`GreelLadderStateV1` splits into `Config *GreelLadderConfig` and
    an empty `Progress *GreelLadderProgress` — decided.** Config is
    `ProductID`, `AccountName`, `ExchangeName` and `GreelerIDs` (fixed
    when `New` spawns
    the bands); `Options` stays top level as on the greeler. Nothing on
    the ladder is written while trading, but the empty Progress keeps the
    same shape as every other state and is where risk-gate state would
    go.
