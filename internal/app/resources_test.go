package app

import (
	"strings"
	"testing"
)

func TestCheckResourcesRaisesAndClears(t *testing.T) {
	h := newHarness(t, baseCfg())
	lim := ResourceLimits{PrivateBytes: 400 << 20, Handles: 3000, Goroutines: 300}

	CheckResources(h.alerts, ProcUsage{PrivateBytes: 74 << 20, Handles: 310, Goroutines: 12}, lim)
	if h.alerts.Has(AlertKeyResources) {
		t.Fatal("normal usage must not alert")
	}
	CheckResources(h.alerts, ProcUsage{PrivateBytes: 650 << 20, Handles: 4100, Goroutines: 12}, lim)
	if !h.alerts.Has(AlertKeyResources) {
		t.Fatal("expected the resources alert")
	}
	msg := h.alerts.Active()[0].Message
	if !strings.Contains(msg, "memory 650 MB (limit 400 MB)") || !strings.Contains(msg, "4100 handles") {
		t.Errorf("message = %q", msg)
	}
	CheckResources(h.alerts, ProcUsage{PrivateBytes: 80 << 20, Handles: 320, Goroutines: 12}, lim)
	if h.alerts.Has(AlertKeyResources) {
		t.Error("alert should clear when usage is back under the limits")
	}
}

func TestIsSystemAlert(t *testing.T) {
	for _, k := range []string{AlertKeyStalled, AlertKeyResources, AlertKeyLowDisk, AlertKeyUndeliveredCap} {
		if !IsSystemAlert(k) {
			t.Errorf("%s should be a system alert", k)
		}
	}
	for _, k := range []string{AlertKeyAuth, SourceAuthAlertKey(SourceAvaya), SourceAuthAlertKey(SourcePorta),
		AlertKeyNoSuccess, AlertKeyFailed, AlertKeyBacklog, AlertKeyUnreadable, AlertKeyUIDValidity} {
		if IsSystemAlert(k) {
			t.Errorf("%s is about Avaya/Telinta/the API, not this PC", k)
		}
	}
}
