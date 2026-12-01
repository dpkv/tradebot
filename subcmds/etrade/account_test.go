// Copyright (c) 2026 Deepak Vankadaru

package etrade

import (
	"strings"
	"testing"

	"github.com/bvk/tradebot/etrade/autologin"
)

func TestFindAccountID(t *testing.T) {
	accounts := []autologin.Account{
		{AccountID: "111", AccountName: "primary"},
		{AccountID: "222", AccountName: "Tradebot"},
		{AccountID: "333", AccountName: "111"}, // a name that is another account's ID
	}
	for _, tc := range []struct {
		id, name, want, err string
	}{
		{"111", "", "111", ""},
		{"333", "", "333", ""},
		{"", "primary", "111", ""},
		{"", "PRIMARY", "111", ""},
		{"", "etrade/primary", "111", ""},
		{"", "ETrade/tradebot", "222", ""},
		{"", "111", "333", ""}, // by name, not the ID 111
		{"primary", "", "", "no etrade account has the id"},
		{"", "222", "", "no etrade account has the name"},
		{"", "etrade/", "", "no etrade account has the name"},
		{"111", "primary", "", "mutually exclusive"},
		{"", "", "", "primary (111), Tradebot (222), 111 (333)"},
	} {
		got, err := findAccountID(accounts, tc.id, tc.name)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("findAccountID(%q, %q) = %q, %v; want error containing %q", tc.id, tc.name, got, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("findAccountID(%q, %q) = %q, %v; want %q", tc.id, tc.name, got, err, tc.want)
		}
	}

	if got, err := findAccountID(accounts[:1], "", ""); err != nil || got != "111" {
		t.Errorf("only account = %q, %v; want 111", got, err)
	}
	if _, err := findAccountID(nil, "", "primary"); err == nil {
		t.Error("no accounts: want an error")
	}
}
