package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// inProcess answers a client's requests from a handler, with no network.
type inProcess struct{ h http.Handler }

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w.Result(), nil
}

// newTestClient is a client of h that never really waits.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	c := New("http://shipdesk.test", "tok")
	c.http = &http.Client{Transport: inProcess{h}}
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, &waits
}

func answer(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestCreateOrderSendsTheToken(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("headers = %v", r.Header)
		}
		answer(w, 201, `{"id":"ord_0001","status":"new"}`)
	})
	o, err := c.CreateOrder(context.Background(), NewOrder{CustomerID: "c1"})
	if err != nil || o.ID != "ord_0001" || !o.Open() {
		t.Errorf("CreateOrder = %+v, %v", o, err)
	}
}

func TestItWaitsLongerEachTime(t *testing.T) {
	c, waits := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { answer(w, 503, "") })
	if _, err := c.Order(context.Background(), "ord_0001"); err == nil {
		t.Fatal("no error")
	}
	if len(*waits) != 3 || (*waits)[0] != 250*time.Millisecond || (*waits)[2] != time.Second {
		t.Errorf("waits = %v", *waits)
	}
}

func TestAMistakeIsNotSentAgain(t *testing.T) {
	calls := 0
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		answer(w, 400, `{"error":{"code":"invalid_request","message":"no lines"}}`)
	})
	_, err := c.CreateOrder(context.Background(), NewOrder{})
	if e, ok := err.(*Error); !ok || e.Code != "invalid_request" || calls != 1 {
		t.Errorf("err = %v after %d calls", err, calls)
	}
}

func TestOrdersFollowsThePages(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "" {
			answer(w, 200, `{"items":[{"id":"a"},{"id":"b"}],"next":"b"}`)
			return
		}
		answer(w, 200, `{"items":[{"id":"c"}],"next":""}`)
	})
	var ids string
	if err := c.Orders(context.Background(), 2, func(o Order) bool { ids += o.ID; return true }); err != nil || ids != "abc" {
		t.Errorf("ids = %q, %v", ids, err)
	}
}

func TestAWebhookWithoutASignatureIsRefused(t *testing.T) {
	if err := VerifyWebhook(http.Header{}, []byte("{}"), []byte("s"), time.Now()); err != ErrBadSignature {
		t.Errorf("= %v", err)
	}
}

func TestSetStatusRefusesShipped(t *testing.T) {
	c := New("http://127.0.0.1:0", "tok")
	if _, err := c.SetStatus(context.Background(), "ord_0001", "shipped"); err == nil {
		t.Error("shipped was accepted")
	}
}
