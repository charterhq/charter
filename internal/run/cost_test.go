package run

import (
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
)

// A run with a call nobody priced records no cost rather than a partial sum.
func TestRecordUnknownCost(t *testing.T) {
	u := addUsage(driver.Usage{Cost: 0.5}, driver.Usage{CostUnknown: true})
	if rec := Record(runRow{Usage: u}, StatusOK, time.Now()); rec["agentic.usage.cost"] != nil {
		t.Fatalf("cost %v, want null", rec["agentic.usage.cost"])
	}
	if rec := Record(runRow{Usage: driver.Usage{Cost: 0.5}}, StatusOK, time.Now()); rec["agentic.usage.cost"] != 0.5 {
		t.Fatalf("cost %v", rec["agentic.usage.cost"])
	}
}
