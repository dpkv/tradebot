// Copyright (c) 2026 Deepak Vankadaru

package greeler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bvk/tradebot/gobs"
	"github.com/bvk/tradebot/optpos"
	"github.com/bvkgo/kv"
)

// recordingMessenger records the greeler's alerts.
type recordingMessenger struct {
	mu   sync.Mutex
	msgs []string
}

func (m *recordingMessenger) SendMessage(_ context.Context, _ time.Time, f string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = append(m.msgs, fmt.Sprintf(f, args...))
}

// buyBack settles pos as bought back for cost after it collected premium,
// and saves it as optpos does.
func buyBack(t *testing.T, e *testEnv, pos *fakePosition, at time.Time, premium, cost string) {
	t.Helper()
	pos.mu.Lock()
	pos.filled = true
	pos.premiums = []*optpos.Premium{{At: at, Value: d(premium), Fee: d("0.65")}}
	pos.closeFact = &gobs.CloseFact{Key: "tx-buy", Contracts: d("1"), Cost: d(cost), Fee: d("0.65")}
	pos.outcomeAt = at
	pos.mu.Unlock()
	pos.settle("closed", nil)
	if err := kv.WithReadWriter(context.Background(), e.db, pos.Save); err != nil {
		t.Fatal(err)
	}
}

// lastAlert is the latest alert, empty if none.
func (m *recordingMessenger) lastAlert() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.msgs) == 0 {
		return ""
	}
	return m.msgs[len(m.msgs)-1]
}

func TestBuyBackWritesNextPosition(t *testing.T) {
	e := newTestEnv(t)
	m := new(recordingMessenger)
	e.rt.Messenger = m
	v := e.newGreeler(testConfig())
	r := e.runner(v)

	first := flipToPut(t, e, v, r)
	startAt := v.current().StartAt
	buyBack(t, e, first, e.clock.Now(), "120", "40")

	e.step(r, "200")
	e.step(r, "200") // a second step changes nothing more
	if v.Mode() != "wheel" || len(v.epochs) != 2 {
		t.Fatalf("mode %s with %d epochs; want the same wheel epoch", v.Mode(), len(v.epochs))
	}
	we := v.current()
	want := v.uid + "/epoch-000001/pos-001"
	if len(we.PositionIDs) != 2 || we.PositionIDs[0] != first.uid || we.PositionIDs[1] != want {
		t.Fatalf("position IDs = %v, want [%s %s]", we.PositionIDs, first.uid, want)
	}
	// Same epoch: its start and dwell clock are untouched.
	if !we.StartAt.Equal(startAt) || we.PendingFlip != "" {
		t.Fatalf("epoch start %s pending %q", we.StartAt, we.PendingFlip)
	}

	// The next position writes a put, with the bought-back contract last.
	next := e.positions[want]
	if next == nil || len(next.opens) != 1 {
		t.Fatalf("next position = %+v", next)
	}
	c := next.opens[0]
	if c.OptionType != "PUT" || c.Last == nil || !c.Last(first.contract.ContractID) || c.Last("other") {
		t.Fatalf("next position's constraint = %+v", c)
	}
	if id, known := v.HeldContract(); !known || id != next.contract.ContractID {
		t.Errorf("HeldContract = %q, %v; want the next contract", id, known)
	}
	if typ, _ := v.Commitment(); typ != "PUT" {
		t.Errorf("Commitment = %q, want PUT", typ)
	}
	if a := m.lastAlert(); !strings.Contains(a, "was bought back manually") || !strings.Contains(a, "$40.00") || !strings.Contains(a, "writing the next PUT") {
		t.Errorf("alert = %q", a)
	}

	// The closed position's premium is realized and its buy-back counted.
	s := v.GetSummary(nil)
	if !s.PremiumValue.Equal(d("120")) || !s.OpenPremiumValue.IsZero() || !s.BuybackValue.Equal(d("40")) || !s.BuybackFees.Equal(d("0.65")) {
		t.Fatalf("summary premium %s open %s buyback %s fees %s", s.PremiumValue, s.OpenPremiumValue, s.BuybackValue, s.BuybackFees)
	}
	if !s.Profit().Equal(d("78.7")) {
		t.Errorf("profit = %s, want 120 - 40 - 0.65 - 0.65 = 78.70", s.Profit())
	}
	if st := v.Status(nil); !st.Profit().Equal(d("78.7")) {
		t.Errorf("status profit = %s, want 78.70", st.Profit())
	}

	// Saved: a reload has both positions and reads the buy-back from the
	// closed position's record. (The fake keeps no legs, so no premium.)
	w := e.reload(v)
	if ids := w.epochs[1].PositionIDs; len(ids) != 2 || ids[1] != want {
		t.Fatalf("reloaded position IDs = %v", ids)
	}
	if ws := w.GetSummary(nil); !ws.BuybackValue.Equal(d("40")) {
		t.Errorf("reloaded buyback = %s, want 40", ws.BuybackValue)
	}

	// The next position's assignment ends the epoch as usual.
	next.settle("assigned", &gobs.AssignmentFact{Key: "tx-assign", Shares: d("100"), Price: d("100")})
	e.step(r, "200")
	if v.Mode() != "grid" || len(v.epochs) != 3 {
		t.Fatalf("mode %s with %d epochs after the assignment", v.Mode(), len(v.epochs))
	}
	holdings, err := v.fold()
	if err != nil {
		t.Fatal(err)
	}
	for i, h := range holdings {
		if !h.Equal(d("25")) {
			t.Fatalf("level %d holds %s, want 25", i, h)
		}
	}
}

func TestBuyBackWithFreezeWheelGoesToGrid(t *testing.T) {
	e := newTestEnv(t)
	m := new(recordingMessenger)
	e.rt.Messenger = m
	v := e.newGreeler(testConfig())
	r := e.runner(v)

	first := flipToPut(t, e, v, r)
	if _, err := v.SetOption("freeze", "wheel"); err != nil {
		t.Fatal(err)
	}
	buyBack(t, e, first, e.clock.Now(), "120", "40")
	e.step(r, "200")
	if v.Mode() != "grid" || len(v.epochs) != 3 || len(v.epochs[1].PositionIDs) != 1 {
		t.Fatalf("mode %s with %d epochs; want grid and no next position", v.Mode(), len(v.epochs))
	}
	if a := m.lastAlert(); !strings.Contains(a, "was bought back manually") || !strings.Contains(a, "back to grid") {
		t.Errorf("alert = %q", a)
	}
}

func TestBuyBackNextPositionAfterRestart(t *testing.T) {
	e := newTestEnv(t)
	v := e.newGreeler(testConfig())
	r := e.runner(v)

	first := flipToPut(t, e, v, r)
	buyBack(t, e, first, e.clock.Now(), "120", "40")
	// The greeler stops before a step sees the close; the restart finds
	// the epoch's last position closed.
	r.stopAll()

	w := e.reload(v)
	wr := e.runner(w)
	e.step(wr, "200")
	want := w.uid + "/epoch-000001/pos-001"
	if ids := w.current().PositionIDs; w.Mode() != "wheel" || len(ids) != 2 || ids[1] != want {
		t.Fatalf("after restart: mode %s position IDs %v", w.Mode(), ids)
	}
	if next := e.positions[want]; next == nil || len(next.opens) != 1 {
		t.Fatalf("next position after restart = %+v", next)
	}
}
