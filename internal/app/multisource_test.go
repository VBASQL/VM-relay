package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// twoSources wires a relay over an Avaya and a PortaSwitch fake, both labelled
// "202" so the test also proves rows from the two cannot collide.
type twoSources struct {
	avaya, porta *fakeSource
	box          *fakeOutbox
	up           *fakeUploader
	alerts       *AlertSet
	relay        *Relay
	clock        *fakeClock
}

func newTwoSources(t *testing.T) *twoSources {
	t.Helper()
	h := newHarness(t, baseCfg()) // reuse its fakes
	porta := &fakeSource{messages: map[uint32]RawMessage{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := NewRelay([]Source{
		{Kind: SourceAvaya, Label: "202", Mail: h.src},
		{Kind: SourcePorta, Label: "202", Mail: porta},
	}, h.box, h.up, h.audio, fakeDisk{free: 100 << 30}, h.clock, h.alerts, log, baseCfg(), t.TempDir())
	r.sleep = func(context.Context, time.Duration) error { return nil }
	h.src.snap.UIDValidity = 100
	return &twoSources{avaya: h.src, porta: porta, box: h.box, up: h.up, alerts: h.alerts, relay: r, clock: h.clock}
}

func addTo(src *fakeSource, uid uint32, at time.Time) {
	src.snap.UIDs = append(src.snap.UIDs, uid)
	src.messages[uid] = RawMessage{UID: uid, ReceivedAt: at, CallerNumber: "8455550000", WAV: []byte("RIFFwav")}
}

func TestBothSourcesHarvestedWithOwnExternalIDs(t *testing.T) {
	ts := newTwoSources(t)
	addTo(ts.avaya, 5, ts.clock.Now())
	addTo(ts.porta, 5, ts.clock.Now()) // same UID and label, different source

	if err := ts.relay.RunCycle(context.Background(), 1); err != nil {
		t.Fatalf("RunCycle: %v", err)
	}
	for _, id := range []string{
		ExternalID(SourceAvaya, "hf", "202", 100, 5),
		ExternalID(SourcePorta, "hf", "202", 0, 5),
	} {
		vm, ok, _ := ts.box.Get(context.Background(), id)
		if !ok {
			t.Fatalf("missing row %s", id)
		}
		if vm.State != StateDelivered || vm.Mailbox != "202" {
			t.Errorf("%s: state=%s mailbox=%q, want delivered/202", id, vm.State, vm.Mailbox)
		}
	}
	if got := ExternalID(SourcePorta, "hf", "202", 0, 5); got != "porta:hf:202:0:5" {
		t.Errorf("porta external_id = %q", got)
	}
}

func TestPortaLoginRefusedDoesNotStopAvaya(t *testing.T) {
	ts := newTwoSources(t)
	addTo(ts.avaya, 5, ts.clock.Now())
	ts.porta.snapErr = apperr.New(apperr.Auth, "porta.login", errors.New("Server.Session.auth_failed"))

	err := ts.relay.RunCycle(context.Background(), 1)
	if !apperr.Is(err, apperr.Auth) {
		t.Fatalf("RunCycle error = %v, want the Porta auth failure returned", err)
	}
	if !ts.alerts.Has(SourceAuthAlertKey(SourcePorta)) {
		t.Error("expected the Porta login alert")
	}
	if ts.alerts.Has(AlertKeyAuth) || ts.alerts.Has(SourceAuthAlertKey(SourceAvaya)) {
		t.Error("a Porta login failure must not raise the API or Avaya alert")
	}
	if vm, ok, _ := ts.box.Get(context.Background(), ExternalID(SourceAvaya, "hf", "202", 100, 5)); !ok || vm.State != StateDelivered {
		t.Errorf("Avaya message state = %s ok=%v, want delivered despite the Porta failure", vm.State, ok)
	}

	// Porta recovers: its alert clears on the next good snapshot.
	ts.porta.snapErr = nil
	if err := ts.relay.RunCycle(context.Background(), 2); err != nil {
		t.Fatalf("RunCycle after recovery: %v", err)
	}
	if ts.alerts.Has(SourceAuthAlertKey(SourcePorta)) {
		t.Error("Porta alert should clear after a good snapshot")
	}
}

func TestExpiredPasswordAlertPointsToWebSelfCare(t *testing.T) {
	alertFor := func(t *testing.T, setting string) string {
		t.Helper()
		ts := newTwoSources(t)
		ts.porta.snapErr = apperr.New(apperr.Auth, "porta.login", &PasswordExpiredError{
			Account: "18455550100", Portal: "https://billing.example:8445", Setting: setting,
			Err: errors.New("You must change your password"),
		})
		if err := ts.relay.RunCycle(context.Background(), 1); !apperr.Is(err, apperr.Auth) {
			t.Fatalf("RunCycle error = %v, want the Porta auth failure returned", err)
		}
		for _, a := range ts.alerts.Active() {
			if a.Key == SourceAuthAlertKey(SourcePorta) {
				return a.Message
			}
		}
		t.Fatal("expected the Porta login alert")
		return ""
	}

	msg := alertFor(t, "PORTA_PASSWORD")
	for _, want := range []string{"password has expired", "web self-care for account 18455550100",
		"https://billing.example:8445", "PORTA_PASSWORD"} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert %q should mention %q", msg, want)
		}
	}
	if strings.Contains(msg, "login refused") {
		t.Errorf("alert %q should not use the generic wording", msg)
	}
	if tokenMsg := alertFor(t, ""); strings.Contains(tokenMsg, ".env") {
		t.Errorf("alert %q should not send a token login to .env", tokenMsg)
	}
}

func TestLockedLoginAlertDoesNotBlameTheCredentials(t *testing.T) {
	ts := newTwoSources(t)
	ts.porta.snapErr = apperr.New(apperr.Auth, "porta.login", &LoginLockedError{
		Account: "18455550100", Err: errors.New("too many times"),
	})
	if err := ts.relay.RunCycle(context.Background(), 1); !apperr.Is(err, apperr.Auth) {
		t.Fatalf("RunCycle error = %v, want the Porta auth failure returned", err)
	}
	var msg string
	for _, a := range ts.alerts.Active() {
		if a.Key == SourceAuthAlertKey(SourcePorta) {
			msg = a.Message
		}
	}
	for _, want := range []string{"locked the login of account 18455550100", "too many attempts", "unlock"} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert %q should mention %q", msg, want)
		}
	}
	if strings.Contains(msg, ".env") {
		t.Errorf("alert %q should not send the reader to .env", msg)
	}
}

func TestAllSourcesDownSendsNothing(t *testing.T) {
	ts := newTwoSources(t)
	addTo(ts.avaya, 5, ts.clock.Now())
	_ = ts.relay.RunCycle(context.Background(), 1) // delivers 5
	before := ts.up.callCount()

	ts.avaya.snapErr = apperr.New(apperr.Retryable, "avaya", errors.New("dial"))
	ts.porta.snapErr = apperr.New(apperr.Retryable, "porta", errors.New("dial"))
	if err := ts.relay.RunCycle(context.Background(), 2); err == nil {
		t.Fatal("expected an error when every source is down")
	}
	if ts.up.callCount() != before {
		t.Error("no upload should be attempted when no source answered")
	}
}

func TestMatchingSourceDoesNotClearAnotherSourcesRebuildAlert(t *testing.T) {
	ts := newTwoSources(t)
	_ = ts.relay.RunCycle(context.Background(), 1) // baselines: avaya 100, porta 0

	ts.avaya.snap.UIDValidity = 200 // Avaya rebuilt; Porta (always 0) still matches
	_ = ts.relay.RunCycle(context.Background(), 2)
	_ = ts.relay.RunCycle(context.Background(), 3)
	if !ts.alerts.Has(AlertKeyUIDValidity) {
		t.Fatal("the Avaya rebuild alert must survive Porta matching its baseline")
	}

	if err := ts.relay.AcknowledgeMailboxChange(context.Background(), "127.0.0.1"); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	_ = ts.relay.RunCycle(context.Background(), 4)
	if ts.alerts.Has(AlertKeyUIDValidity) {
		t.Error("alert should stay cleared after acknowledging")
	}
}

func TestSourceLoginDoesNotClearAPIAuthAlert(t *testing.T) {
	ts := newTwoSources(t)
	addTo(ts.avaya, 5, ts.clock.Now())
	ts.up.script = func(_ Voicemail, _ int) (Result, error) {
		return Result{HTTPStatus: 401}, apperr.New(apperr.Auth, "up", errors.New("401"))
	}
	_ = ts.relay.RunCycle(context.Background(), 1)
	_ = ts.relay.RunCycle(context.Background(), 2) // sources log in fine again

	if !ts.alerts.Has(AlertKeyAuth) {
		t.Error("a successful mailbox login must not clear the API token alert")
	}
}

func TestBacklogAlertRaisedAndCleared(t *testing.T) {
	cfg := baseCfg()
	cfg.BacklogCount = 3
	cfg.MaxSendsPerMin = 1 // one delivery a cycle, so a backlog forms
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	for uid := uint32(1); uid <= 5; uid++ {
		h.addMessage(uid, h.clock.Now())
	}
	_ = h.relay.RunCycle(context.Background(), 1) // 5 found, 1 sent, 4 waiting
	if !h.alerts.Has(AlertKeyBacklog) {
		t.Fatal("expected the backlog alert with 4 waiting and a limit of 3")
	}
	for i := int64(2); i <= 4; i++ {
		h.clock.advance(2 * time.Minute)
		_ = h.relay.RunCycle(context.Background(), i)
	}
	if h.alerts.Has(AlertKeyBacklog) {
		t.Error("backlog alert should clear once fewer than 3 are waiting")
	}
}

func TestSourceNotAnsweringRaisesItsOwnAlertUntilItIsBack(t *testing.T) {
	ts := newTwoSources(t)
	down := SourceDownAlertKey(SourcePorta)
	ts.porta.snapErr = apperr.New(apperr.Retryable, "porta", errors.New("dial timeout"))

	_ = ts.relay.RunCycle(context.Background(), 1)
	if !ts.alerts.Has(down) {
		t.Fatal("expected the PortaSwitch not-answering alert")
	}
	if ts.alerts.Has(SourceDownAlertKey(SourceAvaya)) || ts.alerts.Has(SourceAuthAlertKey(SourcePorta)) {
		t.Error("only the failing source's not-answering alert should be raised")
	}
	if !IsOutageAlert(down) || IsSystemAlert(down) {
		t.Error("a source not answering is an outage, not a system alert")
	}

	// It answers but refuses the login: the login alert replaces it.
	ts.porta.snapErr = apperr.New(apperr.Auth, "porta.login", errors.New("auth_failed"))
	_ = ts.relay.RunCycle(context.Background(), 2)
	if ts.alerts.Has(down) || !ts.alerts.Has(SourceAuthAlertKey(SourcePorta)) {
		t.Error("a refused login should replace the not-answering alert")
	}

	ts.porta.snapErr = nil
	if err := ts.relay.RunCycle(context.Background(), 3); err != nil {
		t.Fatalf("RunCycle after recovery: %v", err)
	}
	if len(ts.alerts.Active()) != 0 {
		t.Errorf("alerts after recovery = %+v, want none", ts.alerts.Active())
	}
}

func TestOutageAlertsAreClassified(t *testing.T) {
	for _, key := range []string{AlertKeyAuth, AlertKeyNoSuccess, SourceAuthAlertKey(SourceAvaya), SourceDownAlertKey(SourceAvaya)} {
		if !IsOutageAlert(key) {
			t.Errorf("%s should be an outage alert", key)
		}
	}
	for _, key := range []string{AlertKeyBacklog, AlertKeyFailed, AlertKeyUnreadable, AlertKeyUIDValidity, AlertKeyStalled, AlertKeyLowDisk} {
		if IsOutageAlert(key) {
			t.Errorf("%s should not be an outage alert", key)
		}
	}
}
