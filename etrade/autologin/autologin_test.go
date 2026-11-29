// Copyright (c) 2026 Deepak Vankadaru

package autologin

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// rejectedPage is E*TRADE's authorize page when it refuses the request,
// as saved on 2026-11-28, without its external script and stylesheet.
const rejectedPage = `<html><body>
<div><img height="27" width="189" alt="ETRADE from Morgan Stanley"></div>
<br>
<div style="width:760px" id="etNoticeBox">
                    Due to a logon delay or other issue, your authentication could not be completed at this time. Please try again.
                </div>
</body></html>`

func TestRejectionNotice(t *testing.T) {
	pw, err := playwright.Run()
	if err != nil {
		t.Skipf("playwright is not available: %v", err)
	}
	defer pw.Stop()
	browser, err := pw.Chromium.Launch()
	if err != nil {
		t.Skipf("chromium is not available: %v", err)
	}
	defer browser.Close()
	page, err := browser.NewPage()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, html, notice string
		rejected           bool
	}{
		{"rejected", rejectedPage, "Due to a logon delay or other issue, your authentication could not be completed at this time. Please try again.", true},
		{"notice on a challenge", `<div id="etNoticeBox">Choose a phone number</div><input type="radio"><button>Continue</button>`, "", false},
		{"accept page", `<button>Accept</button>`, "", false},
	} {
		if err := page.SetContent(tc.html); err != nil {
			t.Fatal(err)
		}
		notice, rejected, err := rejectionNotice(page)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if rejected != tc.rejected || notice != tc.notice {
			t.Errorf("%s: rejectionNotice = %q, %v; want %q, %v", tc.name, notice, rejected, tc.notice, tc.rejected)
		}
	}
}
