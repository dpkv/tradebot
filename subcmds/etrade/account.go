// Copyright (c) 2026 Deepak Vankadaru

package etrade

import (
	"fmt"
	"strings"

	"github.com/bvk/tradebot/etrade/autologin"
)

// Help text for the --account-id and --account-name flags.
const (
	accountIDUsage   = "E*TRADE account ID; at most one of --account-id and --account-name (picked automatically if there is only one account)"
	accountNameUsage = "E*TRADE account name, e.g. primary or etrade/primary; at most one of --account-id and --account-name"
)

// findAccountID returns the ID of the account the --account-id or
// --account-name flag names; at most one may be set. A name matches with or
// without the "etrade/" prefix, ignoring case as the server does. Neither
// picks the only account and is an error when there are several.
func findAccountID(accounts []autologin.Account, id, name string) (string, error) {
	if id != "" && name != "" {
		return "", fmt.Errorf("--account-id and --account-name are mutually exclusive")
	}
	if len(accounts) == 0 {
		return "", fmt.Errorf("etrade has no trading accounts")
	}
	switch {
	case id != "":
		for _, a := range accounts {
			if a.AccountID == id {
				return a.AccountID, nil
			}
		}
		return "", fmt.Errorf("no etrade account has the id %q (accounts: %s)", id, accountNames(accounts))
	case name != "":
		if len(name) > len("etrade/") && strings.EqualFold(name[:len("etrade/")], "etrade/") {
			name = name[len("etrade/"):]
		}
		for _, a := range accounts {
			if strings.EqualFold(a.AccountName, name) {
				return a.AccountID, nil
			}
		}
		return "", fmt.Errorf("no etrade account has the name %q (accounts: %s)", name, accountNames(accounts))
	}
	if len(accounts) != 1 {
		return "", fmt.Errorf("--account-id or --account-name must be specified; etrade has multiple accounts (%s)", accountNames(accounts))
	}
	return accounts[0].AccountID, nil
}

// accountNames lists the accounts as "name (id)" for error messages.
func accountNames(accounts []autologin.Account) string {
	var names []string
	for _, a := range accounts {
		names = append(names, fmt.Sprintf("%s (%s)", a.AccountName, a.AccountID))
	}
	return strings.Join(names, ", ")
}
