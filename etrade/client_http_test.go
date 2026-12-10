// Copyright (c) 2026 Deepak Vankadaru

package etrade

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// htmlNotFound writes the HTML page E*TRADE intermittently answers with.
func htmlNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html;charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(`<!doctype html><html lang="en"><head><title>HTTP Status 404 – Not Found</title></head><body><h1>HTTP Status 404 – Not Found</h1></body></html>`))
}

func fastHTMLRetries(t *testing.T) {
	old := htmlNotFoundDelay
	htmlNotFoundDelay = time.Millisecond
	t.Cleanup(func() { htmlNotFoundDelay = old })
}

func TestHTMLNotFound(t *testing.T) {
	fastHTMLRetries(t)
	ctx := context.Background()
	orderPath := "/v1/accounts/" + testAccountIDKey + "/orders/746"
	order := map[string]any{"OrdersResponse": map[string]any{"Order": []any{map[string]any{"orderId": 746}}}}

	// An HTML 404 is retried, and the GET succeeds once the server answers.
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc(orderPath, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			htmlNotFound(w)
			return
		}
		writeJSON(w, order)
	})
	c := newTestClient(t, mux)
	if o, err := c.GetOrder(ctx, testAccountID, 746); err != nil || o.OrderID != 746 {
		t.Fatalf("GetOrder after two HTML 404s = %v, %v; want order 746", o, err)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("calls = %d, want 3", n)
	}

	// One that keeps failing is an error, but never "does not exist".
	calls.Store(0)
	c = newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		htmlNotFound(w)
	}))
	_, err := c.GetOrder(ctx, testAccountID, 746)
	if err == nil || errors.Is(err, os.ErrNotExist) || !errors.Is(err, errHTMLNotFound) {
		t.Fatalf("GetOrder with HTML 404s = %v; want a transient error, not os.ErrNotExist", err)
	}
	if n := calls.Load(); n != int32(htmlNotFoundRetries+1) {
		t.Errorf("calls = %d, want %d", n, htmlNotFoundRetries+1)
	}

	// A PUT isn't repeated: the cancel fails once, as transient.
	calls.Store(0)
	err = c.CancelOrder(ctx, testAccountID, 746)
	if err == nil || errors.Is(err, os.ErrNotExist) || !errors.Is(err, errHTMLNotFound) {
		t.Fatalf("CancelOrder with an HTML 404 = %v; want a transient error", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("cancel calls = %d, want 1", n)
	}

	// A 404 that isn't an HTML page still means the resource doesn't exist.
	for name, h := range map[string]http.HandlerFunc{
		"plain": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"xml": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("<Error><code>404</code><message>not found</message></Error>"))
		},
	} {
		c := newTestClient(t, h)
		if _, err := c.GetOrder(ctx, testAccountID, 746); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s 404: GetOrder = %v, want os.ErrNotExist", name, err)
		}
	}
}
