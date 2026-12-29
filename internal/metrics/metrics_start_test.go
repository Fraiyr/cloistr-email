package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// The mail-loss alerts read these counters. Each must exist at 0 before
// anything is lost: a series that first appears at 1 shows no increase.
func TestMailLossCountersAreExportedFromStart(t *testing.T) {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			name := f.GetName()
			for _, l := range m.GetLabel() {
				name += "/" + l.GetValue()
			}
			if m.GetCounter() != nil {
				got[name] = m.GetCounter().GetValue()
			}
		}
	}
	for _, name := range []string{
		"cloistr_email_inbound_not_stored_total/temporary",
		"cloistr_email_inbound_not_stored_total/permanent",
		"cloistr_email_inbound_attachments_missing_total",
	} {
		if v, ok := got[name]; !ok || v != 0 {
			t.Errorf("%s: exported=%v value=%v, want 0 from the start", name, ok, v)
		}
	}
}
