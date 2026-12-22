//go:build unit

package candy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReportSummary(t *testing.T) {
	r := Report{AdminID: 91234, Planned: 5}
	r.Summarize()
	if r.Stats.Accuracy != nil || r.Random.Accuracy != nil || r.Fixed.Accuracy != nil {
		t.Fatal("no scored samples have no accuracy")
	}
	r.Rounds = []Round{
		{Kind: "fixed", Status: "correct", Called: true},
		{Kind: "random", Status: "correct", Called: true},
		{Kind: "random", Status: "incorrect", Called: true},
		{Kind: "random", Status: "ungradable", Called: true},
		{Kind: "random", Status: "failed", Called: true},
	}
	r.Summarize()
	r.Summarize()
	if r.Stats.Calls != 5 || r.Stats.Completed != 5 || r.Stats.Scored != 3 ||
		r.Stats.Correct != 2 || r.Stats.Incorrect != 1 || r.Stats.Ungradable != 1 || r.Stats.Failed != 1 ||
		r.Stats.Accuracy == nil || *r.Stats.Accuracy != 2.0/3 || r.Fixed.Accuracy == nil || *r.Fixed.Accuracy != 1 ||
		r.Random.Accuracy == nil || *r.Random.Accuracy != 0.5 || r.Random.Calls != 4 {
		t.Fatalf("wrong totals %+v", r)
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "91234") {
		t.Fatal("private data in report")
	}
	r.Rounds = []Round{{Kind: "random", Status: "cancelled", Called: true}, {Kind: "fixed", Status: "failed"}, {Kind: "random", Status: "running", Called: true}}
	r.Summarize()
	if r.Stats.Calls != 2 || r.Stats.Completed != 1 || r.Stats.Cancelled != 1 || r.Stats.Scored != 0 || r.Stats.Accuracy != nil {
		t.Fatal("cancelled, preflight and in-flight requests are distinct")
	}
}

func TestOptionsCheck(t *testing.T) {
	opt := Options{Models: []Model{{ID: "gpt-5.4", Efforts: []string{"medium", "ultra"}}}}
	if opt.Check("gpt-5.4", "medium") != "" || opt.Check("gpt-5.4", "") != "unsupported_effort" || opt.Check("gpt-5.4", "max") != "unsupported_effort" || opt.Check("gpt-5.4x", "medium") != "unsupported_model" {
		t.Fatal("an exact model and effort are required")
	}
	if opt.Check("gpt-5.4", "ultra") != "unsupported_effort" {
		t.Fatal("model metadata cannot authorize a non-wire effort")
	}
	opt.UnavailableReason = "account_unavailable"
	if opt.Check("gpt-5.4", "medium") != opt.UnavailableReason {
		t.Fatal("disabled account was allowed")
	}
}
