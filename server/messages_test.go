// Copyright (c) 2026 Deepak Vankadaru

package server

import (
	"context"
	"testing"

	"github.com/bvk/tradebot/namer"
	"github.com/bvkgo/kv"
	"github.com/bvkgo/kvbadger"
	"github.com/dgraph-io/badger/v4"
)

func TestNameJobs(t *testing.T) {
	ctx := context.Background()
	bdb, err := badger.Open(badger.DefaultOptions("").WithInMemory(true).WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bdb.Close() })
	db := kvbadger.New(bdb, func(string) bool { return true })

	const (
		named   = "11111111-2222-4333-8444-555555555555"
		unnamed = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)
	setName := func(ctx context.Context, rw kv.ReadWriter) error {
		return namer.SetName(ctx, rw, "soxl-wheel-2", named, "Greeler")
	}
	if err := kv.WithReadWriter(ctx, db, setName); err != nil {
		t.Fatal(err)
	}

	s := &Server{db: db}
	for _, tc := range []struct{ in, want string }{
		{"Greeler " + named + " flipped to wheel mode.", "Greeler soxl-wheel-2 flipped to wheel mode."},
		{"Option position " + named + "/epoch-000001/pos-001: bought back.", "Option position soxl-wheel-2/epoch-000001/pos-001: bought back."},
		{named + " asks: sell 1 PUT.", "soxl-wheel-2 asks: sell 1 PUT."},
		{"Greeler " + unnamed + " of ladder " + named + " failed.", "Greeler " + unnamed + " of ladder soxl-wheel-2 failed."},
		{"No job here.", "No job here."},
	} {
		if got := s.nameJobs(ctx, tc.in); got != tc.want {
			t.Errorf("nameJobs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := (&Server{}).nameJobs(ctx, named); got != named {
		t.Errorf("without a database = %q, want the UID", got)
	}
}
