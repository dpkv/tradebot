# Story: manual buy-backs — a wheel epoch holds a list of positions

Companion to [optpos-story.md](optpos-story.md) (scenarios 2 and 6, the v2
notes), [greeler-story.md](greeler-story.md) (the wheel epoch's life),
[gobs-story.md](gobs-story.md) (scenario 3a, `Epochs`),
[etrade-options-story.md](etrade-options-story.md) (scenario 6, settlement)
and [accounting-story.md](accounting-story.md).

v1 holds every written contract to settlement (project.md decision 8). An
operator can still buy a contract back by hand at the broker, say to take
profit early on a put that has lost most of its value. Today that strands
the greeler. This story makes a manual buy-back end the contract cleanly
while the greeler keeps wheeling on another contract, without leaving the
wheel epoch.

Tradebot placing its own closes (profit-take, loss-close) and rolls stay
in v2 under `RollPolicy`. Scenario 9 shows they fit the same records.

---

## Scenario walkthrough

### 1. What goes wrong today

The operator buys back the greeler's put at E*TRADE. The broker records a
"Bought To Cover" transaction on the contract, and the account no longer
holds it.

- **Settlement ignores the buy-back.** `settlementKind`
  (`etrade/option_account.go`) classes any transaction type containing
  "bought" or "sold" as `"trade"`, and `getOptionsSettlement` skips those
  without an alert. Only "assign" or "expir" transactions end a contract,
  and an account that no longer holds the contract gets neither, so the
  answer is `open` forever.
- **The position never ends.** `checkSettlement` (`optpos/optpos.go`)
  returns without recording anything unless the status is `assigned` or
  `expired`. Past expiry, `Check` treats the position as settling and
  waits. Nothing alerts or times out.
- **The greeler is stuck in wheel mode.** `stepWheel` leaves the epoch only
  once `Outcome` is set, and with the sale filled the `backToGrid`/`Abandon`
  route is closed too. No contracts are written and no grid trading
  happens. A ladder keeps counting the contract against its gates.
- **The buy-back's cost is lost.** Accounting knows only the opening
  sale's premium, so profit overstates by the cost of closing.
- **No way out by hand.** No subcommand ends a position; only editing the
  record with `tradebot db` or cancelling the job.

### 2. What a buy-back means

A buy-back means **"close this contract, keep wheeling"**:

- the contract's position ends with a new outcome, `closed`, that carries
  the buy-back's cost;
- the greeler stays in the same wheel epoch and starts the next position
  at once. The dwell clock isn't involved: the greeler never left the
  wheel;
- the contract just closed stays a valid candidate but is the selector's
  last choice for the rest of the epoch (scenario 6).

An operator who wants to stop wheeling instead sets `freeze=wheel` while
the job is paused, before buying back (scenario 5).

### 3. Records: a wheel epoch holds a list of positions

`gobs.GreelEpoch.PositionID string` becomes `PositionIDs []string`. An
`optpos.Position` still covers one contract with one terminal outcome. The
epoch keeps one entry per unbroken wheel stretch, so gobs-story's rule
holds: each epoch is one mode period.

Rules for the list:

- every position but the last ended `closed`;
- only the last can be open, `assigned`, `expired` or `unfilled`, and only
  those three end the epoch;
- so an epoch has at most one assignment, and the share-attribution replay
  (`fold`) and the tax-lot code (`taxlots.go`) keep working on "the
  epoch's assignment", read from its last position.

**UIDs name the path explicitly:**

```
<greeler>/epoch-%06d/pos-%03d/leg-%06d
```

- `epoch-%06d` is the epoch's index in `Epochs`, as grid limiters
  already use (`<greeler>/epoch-%06d/level-%03d/buy-%06d`);
- `pos-%03d` is the position's index in the epoch's `PositionIDs`;
- `leg-%06d` is unchanged: optpos already names its legs
  `<position>/leg-%06d`, so only `flipToWheel`'s position UID changes,
  from `<greeler>/pos-%06d` to `<greeler>/epoch-%06d/pos-000`.

Any record's key says which epoch and position it belongs to, and no two
positions can share a UID.

**No compatibility with old records.** `PositionID` is removed, not kept
for decoding. No live greeler has records that need migrating; old jobs
are re-created.

`position` in this story means `optpos.Position`. Its `Legs` don't change:
they are the attempts to *sell* one position's contract (optpos-story
scenario 2). A manual buy-back isn't a tradebot order, so it adds no leg.

### 4. Detecting a close

Settlement is checked once an hour (`settlementInterval`), fine for
expiries but slow for a switch the operator is waiting on. Asking for the
account's transactions more often, per greeler, would add calls against
E*TRADE's rate limits (they already show up at startup).

The trigger is the **portfolio snapshot** instead. `goTrackPortfolio`
already refreshes every account's portfolio every minute. The account
gets one new method:

```go
// GetOptionHolding returns how many contracts of contractID this account
// holds short, from the latest portfolio snapshot; zero if none.
GetOptionHolding(ctx context.Context, contractID string) (decimal.Decimal, error)
```

The snapshot already holds option positions: `positionsMap` stores every
position, and only the tax-lot fetch skips non-equity ones. What's
missing is parsing the option's identity. `portfolioPosition.Product`
gains `callPut`, `expiryYear`, `expiryMonth`, `expiryDay` and
`strikePrice`, the names the transaction product already uses, and
`GetOptionHolding` matches them the way `isContractTransaction` does.
The holding is the absolute quantity of a `SHORT` position. (TODO 3:
confirm the portfolio's field names and quantity sign.)

`Check` compares it with the contracts the position sold, on every call
while the sale has filled and expiry hasn't come, from `holdingGrace` (5
minutes) after the sale's last fill: a snapshot taken just before the fill
doesn't show the contract yet.

- **Still held in full:** nothing to do; the hourly settlement check runs
  as today.
- **Held in part:** a partial buy-back. Out of scope: alert once (scenario
  8) and keep the position open.
- **Not held:** the contract has left the account. Run the settlement
  check now, ignoring the hourly interval, and keep running it every
  `closeCheckInterval` (5 minutes) until it gives an answer.

**Settlement learns `closed`.** `GetOptionsSettlement` reports a new
status, `closed`, when the contract's transactions include buys ("bought"
in the type) covering every contract the account sold. (TODO 2: confirm
the type string.) `settlementKind` gains a `bought` kind, split from
`sold`, which stays a plain trade. With:

```go
type OptionsSettlement struct {
	Status    string // "open" | "assigned" | "expired" | "closed"
	...
	Cost decimal.Decimal // closed only: dollars paid to buy back, fees excluded
}
```

Sales ("sold" in the type) and buys are counted over the lookback: the
contract is `closed` once the buys cover every contract sold. So a contract
bought back and written again stays `open` until its second buy-back.
`Key`, `At`, `Contracts`, `Fee` and `Cost` (contracts × price × 100) are
the last buy's. Precedence stays: `assigned`, then `expired`, then
`closed`, then `open`.

Only broker records decide the outcome, as today: the portfolio only says
*when to look*. If the holding is gone but no transaction has posted yet,
the position waits for it. (TODO 1: how long that wait is.)

### 5. The greeler on a close: next position, same epoch

`checkSettlement` records `closed` like the other outcomes: it stops any
live order (there shouldn't be one) and saves the outcome with a
`CloseFact`:

```go
// CloseFact is what a buy-back cost. Set iff Outcome is "closed".
type CloseFact struct {
	Key       string          // broker transaction ID of the last buy
	Contracts decimal.Decimal
	Cost      decimal.Decimal // dollars paid, fees excluded
	Fee       decimal.Decimal
}
```

On the next step, `stepWheel` sees the last position ended `closed`:

1. **If `freeze=wheel` or `retire` is set**, it ends the epoch and goes to
   grid, as for any other outcome. Those options mean "no new wheel
   positions", and a buy-back doesn't override them.
2. **Otherwise** it creates the next position and appends its UID to the
   epoch's `PositionIDs`, saving both in one transaction before anything
   is placed (the same write-ahead order as `flipToWheel`), then calls
   `Open` with the same option type. Holdings haven't moved, since a
   buy-back moves no shares, so the levels still qualify.
3. The new position starts **unsold**, and the existing unsold-position
   rule applies unchanged: if spot comes back near the levels and stays
   for the dwell time, the position is abandoned (`unfilled`) and the
   greeler goes to grid. A buy-back made while spot is near the levels
   takes that route on its own.

No admission from the ladder's risk gates is needed. One contract left
and one replaces it, and put exposure is counted at the strike bound
(risk-gates-story scenario 3), which hasn't changed. The greeler counts as
holding a contract throughout.

With `wheel-approval=manual`, the new position asks for approval like any
other. `v.opened` is reset for the new position.

**Crash between steps.** If the greeler stops after the close is saved but
before the next position is appended, the restarted greeler finds the
epoch's last position `closed` and does step 2 then. Nothing is lost or
done twice.

### 6. Closed contracts are the last choice

The selector sorts candidates by nearest expiry, then the strike closest
to the levels. `Constraint` gains a set it sorts last:

```go
// Last reports contracts to choose only when nothing else qualifies: the
// ones this wheel epoch already bought back. Nil means none.
Last func(contractID string) bool
```

Every candidate `Last` claims sorts after every one it doesn't; within
each group the order is unchanged. A closed contract is picked only when
nothing else passes the filters.

The greeler builds the set from the contracts of the current epoch's
`closed` positions, which it has loaded, so it needs no new state. It
empties when the epoch ends. The ladder's `Exclude` still applies first: a closed contract
isn't held, so a sibling may hold it, in which case it's excluded
outright.

### 7. Accounting

A closed position's premium and its buy-back both count, and the premium
is no longer open:

- `optpos.Facts` gains `Close *gobs.CloseFact`, read from the position's
  record like `Assignment`, and `ContractID`.
- `gobs.Summary` and `trader.Summary` gain `BuybackValue` and
  `BuybackFees`. `Profit` subtracts them: premium kept is premium minus
  buy-backs minus every fee. `Fees` includes the buy-back fees, but the
  buy-back value doesn't count toward `FeePct`'s traded value, which stays
  stock and premium.
- `fills` and `addPremiums` walk every position of every wheel epoch, not
  one per epoch. An epoch's premiums are counted as open only while its
  position is the open one; a closed position's are realized.
- `tradebot greeler get` and the summaries show the buy-back lines.

### 8. Alerts

Through the messenger, once per process each:

- a close recorded: "Greeler X: SOXL 2026-12-11 40 PUT was bought back
  manually for $Y; writing the next PUT on SOXL (etrade/primary)." In v1
  every buy-back is manual, so the message says so (TODO in scenario 9);
- a partial buy-back (scenario 4), which stays open until a person looks.
  optpos sends it, through the messenger the greeler hands each position
  (`SetMessenger`, like `SetApprover`).

### 9. How v2 rolls fit

A roll is one spread order: buy to close the current contract and sell to
open the next. In these records it is **position N ending `closed` and
position N+1 appended already sold**, both from the same fill and saved in
one transaction. So manual buy-backs and rolls share one record format.

This replaces the optpos-story v2 note that a roll stays inside one
`optpos.Position` and refreshes its contract.

Open for the roll story, not this one:

- whether E*TRADE's spread-order fills report a price per leg, which
  accounting needs to split close cost from new premium;
- which record owns the spread order: the new position's opening leg, or
  the epoch;
- tradebot's own buy-to-close (profit-take, loss-close) would be closing
  legs on the position being closed.
- **TODO: the close alerts say "bought back manually"** (scenario 8),
  true in v1 only. Once tradebot closes and rolls on its own, the message
  should say which: manual, a profit-take, a loss-close or a roll, e.g.
  from the closing record's `Intent` or whether the buy has a tradebot
  client ID.

### 10. Out of scope

- **Partial buy-backs** of a multi-contract sale (greelers write one
  contract; scenario 4 alerts).
- **Buy-backs tradebot places** (profit-take, loss-close) and **rolls**:
  v2.
- **Buying back a call** works the same way: the levels still hold their
  shares, so the next position writes another call.

---

## Code

| Change | Where |
|---|---|
| `GreelEpoch.PositionIDs` replaces `PositionID`; UIDs `epoch-%06d/pos-%03d` | `gobs/greeler.go`, `greeler/greeler.go`, `greeler/run.go` (`flipToWheel`) |
| `CloseFact`, `Outcome` "closed", `Summary.Buyback*` | `gobs/optpos.go`, `gobs/summary.go`, `trader/summary.go` |
| `GetOptionHolding` on `OptionsAccount`; option fields on `portfolioPosition.Product` | `exchange/api.go`, `etrade/client.go`, `etrade/option_account.go` |
| Settlement status `closed` with `Cost`; `bought` split from `sold` in `settlementKind` | `exchange/api.go`, `etrade/option_account.go` |
| Close detection in `Check`; `closed` outcome in `checkSettlement` | `optpos/optpos.go` |
| `Facts.Close`, `Facts.ContractID` | `optpos/facts.go` |
| `Constraint.Last`, sorted last in `Select` | `optpos/optpos.go`, `optpos/selector.go` |
| Next position on `closed`; epoch helpers for "last position" | `greeler/run.go`, `greeler/greeler.go` |
| Every position in `fills`, `addPremiums`, `refreshFacts`; `Buyback*` in status | `greeler/accounting.go`, `greeler/status.go` |
| Assignment read from the epoch's last position | `greeler/taxlots.go` |
| Buy-back lines in views and summaries | `subcmds/greel/` |

Docs to update with the code: gobs-story (the epoch record),
optpos-story (the `closed` outcome; the v2 roll note per scenario 9),
project.md (the position lifecycle's outcomes) and etrade-options-story
(scenario 6).

---

## Decisions made at this checkpoint

1. **A buy-back means "close this contract, keep wheeling"** (scenario 2).
   Stopping is `freeze=wheel`, set before buying back.
2. **A wheel epoch holds a list of positions; each position is one
   contract** (scenario 3). Chosen over consecutive wheel epochs, which
   break "one epoch is one mode period", and over one position moving
   between contracts, which changes optpos's lifecycle, settlement and
   accounting.
3. **The dwell clock is untouched by a buy-back**: the greeler never leaves
   the wheel epoch. The unsold-position rule still returns it to grid when
   spot comes back near the levels (scenario 5).
4. **`closed` is a fourth terminal outcome**, decided from broker
   transactions like the others, carrying a `CloseFact` (scenarios 4, 5).
5. **The portfolio snapshot triggers the check; transactions decide**
   (scenario 4). Polling transactions per greeler would cost rate limit.
6. **Closed contracts are the selector's last choice, not excluded**, for
   the rest of the epoch, from saved records (scenario 6).
7. **No risk-gate admission for the next position**: the contract count
   and the put exposure don't change (scenario 5).
8. **`freeze=wheel` and `retire` end the epoch on a close** (scenario 5).
9. **Buy-backs are their own `Summary` lines**, subtracted in `Profit`
   (scenario 7).
10. **Partial buy-backs alert and stay open** (scenarios 4, 8).
11. **Rolls are position N closed plus position N+1 sold, in the same
    epoch** (scenario 9), superseding the optpos-story v2 note.
12. **UIDs are `<greeler>/epoch-%06d/pos-%03d/leg-%06d`**, with no
    compatibility for old records (scenario 3).

## TODOs to verify against E*TRADE

The design proceeds on the assumptions below. Each needs one look at a
real response; the walkthrough after the list collects all three from a
single buy-back. Fixtures in `etrade/option_account_test.go` are updated
from what it captures.

**Answered by the first real buy-back** (2026-12-01, SOXL 12/11/26 40P,
bought back at 09:17 PT):

1. The holding left the portfolio snapshot within two minutes (detected
   09:18:43), and the transaction was dated 09:19:33 and listed minutes
   later. Waiting on transactions is enough; no order-list fallback.
2. The buy-back posted as plain `"Bought"`, quantity `1`, its fee in
   `brokerage.fee`; the sale as `"Sold Short"`, quantity `-1`. Matching
   "bought" covers it.
3. The portfolio fields matched as assumed: the holding check saw the
   short position all night and saw it go after the fill.

It also showed what none of the TODOs asked: **a transaction's
`expiryYear` is two digits** (`26`), while quotes, orders and the
portfolio give `2026`. No transaction ever matched a contract, so
assignment and expiry would have gone unseen too.
`NewTransactionFromAPI` now expands it to four digits.

The original assumptions, for the record:

1. **How soon the buy-back's transaction posts.**
   *Assumed:* within minutes, so waiting on transactions (scenario 4) is
   enough.
   *If it posts end of day:* the greeler idles in the wheel epoch until
   then. The fallback is reading the fill from the account's order list
   (`Client.ListOrders`, status `EXECUTED`), which shows it at once.
   `GetOptionsOrderByClientID` can't find it, since a manual order has no
   tradebot client ID. That adds a second source of truth, so it's built
   only if the delay is real.
2. **The transaction type string.**
   *Known:* tradebot's own sale posts as `"Sold Short"` (the settlement
   test fixtures).
   *Assumed:* the buy-back posts as `"Bought To Cover"`, with a positive
   quantity and its fee in `brokerage.fee`. Matching "bought" covers that
   and `"Bought To Close"`.
3. **The portfolio's option fields.**
   *Known:* option positions are in the snapshot, with `securityType`
   `"OPTN"` and `symbol` the underlying.
   *Assumed:* `Product` carries `callPut`, `expiryYear`, `expiryMonth`,
   `expiryDay` and `strikePrice`, named as in transactions, and a short
   position has `positionType` `"SHORT"`. The quantity's sign is
   unknown; taking its absolute value works either way. Also unknown:
   whether `expiryYear` is a string here, as it sometimes is in
   transactions.

### Walkthrough

Use a contract the greeler doesn't hold, so its records aren't touched:
sell one cheap, far out-of-the-money put by hand and buy it back. That
costs the round trip's spread and fees.

1. **Find the account key.**
   `tradebot etrade wget https://api.etrade.com/v1/accounts/list`
   Note the `accountIdKey` of the account the greeler trades. Below it is
   `KEY`.
2. **Before buying back** (the put is held short):
   `tradebot etrade wget "https://api.etrade.com/v1/accounts/KEY/portfolio" --output-file before.json`
   This answers TODO 3: look at the option position's `Product`,
   `quantity` and `positionType`.
3. **Buy it back** at E*TRADE. Note the time of the fill.
4. **Right after the fill**, save all three:
   ```
   tradebot etrade wget "https://api.etrade.com/v1/accounts/KEY/portfolio" --output-file after.json
   tradebot etrade wget "https://api.etrade.com/v1/accounts/KEY/orders?status=EXECUTED&securityType=OPTN" --output-file orders.json
   tradebot etrade wget "https://api.etrade.com/v1/accounts/KEY/transactions?startDate=MMDDYYYY&endDate=MMDDYYYY" --output-file tx-0.json
   ```
   `after.json` should no longer list the contract. `orders.json` shows
   whether the fill is visible at once.
5. **Repeat the transactions fetch** every 15 minutes (`tx-1.json`, ...)
   until a transaction for the contract with "bought" in its type
   appears. The time it took answers TODO 1, and the transaction answers
   TODO 2. If it hasn't appeared by the close, fetch once more the next
   morning.
6. **Share the files** (with account numbers removed) and the fill time,
   and the fixtures and assumptions here are updated to match.
