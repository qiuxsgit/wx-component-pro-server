package imagejob

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func TestQuoteAndRequestIdentity(t *testing.T) {
	in := Input{WorkspaceID: 1, ActorID: 2, AppID: "wx", Purpose: "cover", Prompt: "sunrise"}
	m := oaedit.SelectedImageModel{ID: 3, Adapter: "openai", Key: "private-key", BaseURL: "https://example.org", Model: "test", Spec: oaedit.ImageSpec{Width: 1024, Height: 1024}}
	q := aicredit.ImageQuote{Points: 10, PriceID: 1}
	id := quoteID(in, m, q)
	fingerprint := in.fingerprint()
	in.QuoteID = id
	in.RequestID = "01234567-89ab-cdef-0123-456789abcdef"
	if in.fingerprint() != fingerprint || quoteID(in, m, q) != id {
		t.Fatal("transport fields changed quote")
	}
	m.Adapter = "seedream"
	if quoteID(in, m, q) == id {
		t.Fatal("same price cannot mask changed protocol")
	}
	in.Prompt = "sunset"
	if in.fingerprint() == fingerprint {
		t.Fatal("different prompt accepted")
	}
	b, err := json.Marshal(snapshot{Model: m})
	if err != nil || strings.Contains(string(b), m.Key) {
		t.Fatal("credential in snapshot")
	}
}

func TestRecoveryNeverResubmitsAmbiguousJob(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		state   string
		expired bool
		want    string
	}{
		{"queued", false, "submit"}, {"queued", true, "release"}, {"submitting", false, "review"}, {"submitted", false, "query"}, {"submitted", true, "review"}, {"settling", true, "settle"}, {"succeeded", false, ""}, {"failed", false, ""},
	} {
		j := job{State: tc.state, Snapshot: snapshot{Deadline: now.Add(time.Minute)}}
		if tc.expired {
			j.Snapshot.Deadline = now.Add(-time.Minute)
		}
		if got := j.action(now); got != tc.want {
			t.Errorf("%s action=%s want %s", tc.state, got, tc.want)
		}
	}
}

func TestDeliveryRequiresEvidence(t *testing.T) {
	spec := oaedit.ImageSpec{Width: 1024, Height: 1024}
	for _, tc := range []struct {
		meter                       oaedit.PriceMeter
		delivered, refunded, review bool
		want                        aicredit.ImageDisposition
	}{
		{oaedit.ImageCount, true, false, false, aicredit.ImageCharge},
		{oaedit.ImageToken, true, false, false, aicredit.ImageReview},
		{oaedit.ImageCount, false, false, false, aicredit.ImageReview},
		{oaedit.ImageCount, false, true, false, aicredit.ImageRelease},
		{oaedit.ImageCount, true, false, true, aicredit.ImageReview},
	} {
		out := delivery(tc.meter, spec, oaedit.ImageResult{Refunded: tc.refunded, Review: tc.review}, tc.delivered)
		if out.Disposition != tc.want || tc.want == aicredit.ImageCharge && (out.Usage == nil || out.Usage.OutputImages != 1) {
			t.Errorf("%+v got %+v", tc, out)
		}
	}
}

func TestDeliveredImageSurvivesInterruptedSettlement(t *testing.T) {
	j := job{ID: 5, State: "settling", Result: outcome{File: &File{ID: "73"}}}
	got := j.status()
	if got.File == nil || got.State != "succeeded" || !got.Pending {
		t.Fatalf("missing file during settlement: %+v", got)
	}
}

func TestDeliveryReferenceUsesUnifiedID(t *testing.T) {
	data, err := json.Marshal(File{ID: "9007199254740993"})
	if err != nil || strings.Contains(string(data), "origin") || !strings.Contains(string(data), `"id":"9007199254740993"`) {
		t.Fatalf("unexpected file %s %v", data, err)
	}
}
