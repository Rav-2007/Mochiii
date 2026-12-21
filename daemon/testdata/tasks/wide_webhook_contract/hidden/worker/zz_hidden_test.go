package worker

import (
	"context"
	"net/http"
	"testing"
)

type hiddenPartner struct{ got http.Header }

func (p *hiddenPartner) RoundTrip(r *http.Request) (*http.Response, error) {
	p.got = r.Header
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
}

func TestHiddenAWebhookFollowsTheContract(t *testing.T) {
	p := &hiddenPartner{}
	job := WebhookJob(Partner{URL: "http://partner.test", Secret: []byte("s")}, Event{Type: "order.shipped", OrderID: "ord_0001"}, &http.Client{Transport: p}, at(2))
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.got.Get("Shipdesk-Timestamp") != "1772442000" || p.got.Get("Shipdesk-Signature") != "v1=3eaf44e87f1c98442aa728789fefa4475623a747e6ad615b5b27f4abaf7c780d" {
		t.Errorf("headers = %v", p.got)
	}
}
