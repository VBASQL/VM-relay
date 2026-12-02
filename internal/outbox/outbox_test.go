package outbox

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sampleVM(id string, uid uint32, received time.Time) app.Voicemail {
	return app.Voicemail{
		ExternalID: id, Mailbox: "202", UIDValidity: 1, UID: uid,
		ReceivedAt: received, State: app.StateNew,
		FirstSeenAt: received, UpdatedAt: received,
	}
}

func TestAddIsIdempotent(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	vm := sampleVM("avaya:hf:202:1:5", 5, time.Now())
	if err := s.Add(ctx, vm); err != nil {
		t.Fatalf("Add: %v", err)
	}
	// Re-adding must be a no-op, not an error or a duplicate.
	if err := s.Add(ctx, vm); err != nil {
		t.Fatalf("second Add: %v", err)
	}
	n, err := s.CountState(ctx, app.StateNew)
	if err != nil {
		t.Fatalf("CountState: %v", err)
	}
	if n != 1 {
		t.Errorf("new count = %d, want 1 (no duplicate)", n)
	}
}

func TestKnown(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if known, _ := s.Known(ctx, "202", 1, 5); known {
		t.Fatal("unexpectedly known before Add")
	}
	_ = s.Add(ctx, sampleVM("avaya:hf:202:1:5", 5, time.Now()))
	if known, _ := s.Known(ctx, "202", 1, 5); !known {
		t.Error("should be known after Add")
	}
}

func TestRecordAttemptDelivered(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	id := "avaya:hf:202:1:5"
	_ = s.Add(ctx, sampleVM(id, 5, time.Now()))

	now := time.Now()
	if err := s.RecordAttempt(ctx, id, app.Attempt{At: now, HTTPStatus: 200, NewState: app.StateDelivered}); err != nil {
		t.Fatalf("RecordAttempt: %v", err)
	}
	vm, ok, err := s.Get(ctx, id)
	if err != nil || !ok {
		t.Fatalf("Get: %v ok=%v", err, ok)
	}
	if vm.State != app.StateDelivered {
		t.Errorf("state = %s, want delivered", vm.State)
	}
	if vm.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", vm.Attempts)
	}
	if vm.DeliveredAt.IsZero() {
		t.Error("delivered_at not set")
	}
	last, ok, _ := s.LastSuccess(ctx)
	if !ok || last.IsZero() {
		t.Error("LastSuccess should report the delivery")
	}
}

func TestDueSelectsNewAndReadyRetries(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Now()

	_ = s.Add(ctx, sampleVM("id-new", 1, now.Add(-3*time.Minute)))

	future := sampleVM("id-retry-future", 2, now.Add(-2*time.Minute))
	_ = s.Add(ctx, future)
	_ = s.RecordAttempt(ctx, "id-retry-future", app.Attempt{At: now, NewState: app.StateRetrying, NextRetry: now.Add(time.Hour)})

	ready := sampleVM("id-retry-ready", 3, now.Add(-time.Minute))
	_ = s.Add(ctx, ready)
	_ = s.RecordAttempt(ctx, "id-retry-ready", app.Attempt{At: now, NewState: app.StateRetrying, NextRetry: now.Add(-time.Minute)})

	due, err := s.Due(ctx, now, 10)
	if err != nil {
		t.Fatalf("Due: %v", err)
	}
	got := map[string]bool{}
	for _, v := range due {
		got[v.ExternalID] = true
	}
	if !got["id-new"] || !got["id-retry-ready"] {
		t.Errorf("Due missing expected rows: %v", got)
	}
	if got["id-retry-future"] {
		t.Error("Due included a retry whose time has not arrived")
	}
}

func TestRequeueAndMarkSkipped(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	id := "avaya:hf:202:1:9"
	_ = s.Add(ctx, sampleVM(id, 9, time.Now()))
	_ = s.RecordAttempt(ctx, id, app.Attempt{At: time.Now(), HTTPStatus: 422, Err: "bad", NewState: app.StateFailed})

	if err := s.Requeue(ctx, id); err != nil {
		t.Fatalf("Requeue: %v", err)
	}
	vm, _, _ := s.Get(ctx, id)
	if vm.State != app.StateNew || vm.LastError != "" {
		t.Errorf("after requeue: state=%s lastErr=%q", vm.State, vm.LastError)
	}

	if err := s.MarkSkipped(ctx, id); err != nil {
		t.Fatalf("MarkSkipped: %v", err)
	}
	vm, _, _ = s.Get(ctx, id)
	if vm.State != app.StateSkipped {
		t.Errorf("state = %s, want skipped", vm.State)
	}
}

func TestHistoryDeletionKeepsUndelivered(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	old := time.Now().Add(-100 * 24 * time.Hour)

	// A delivered old row (purgeable) and an undelivered old row (must be kept).
	_ = s.Add(ctx, sampleVM("delivered-old", 1, old))
	_ = s.RecordAttempt(ctx, "delivered-old", app.Attempt{At: old, HTTPStatus: 200, NewState: app.StateDelivered})

	undelivered := sampleVM("new-old", 2, old)
	_ = s.Add(ctx, undelivered) // stays new, updated_at = old

	ids, err := s.PurgeCandidates(ctx, time.Now().Add(-90*24*time.Hour), 100)
	if err != nil {
		t.Fatalf("PurgeCandidates: %v", err)
	}
	if len(ids) != 1 || ids[0] != "delivered-old" {
		t.Fatalf("candidates = %v, want only delivered-old", ids)
	}
	// Even if asked to, DeleteHistory never removes an undelivered row.
	n, err := s.DeleteHistory(ctx, []string{"delivered-old", "new-old"})
	if err != nil {
		t.Fatalf("DeleteHistory: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted %d, want 1", n)
	}
	if _, ok, _ := s.Get(ctx, "new-old"); !ok {
		t.Error("undelivered row was purged; it must never be")
	}
	if _, ok, _ := s.Get(ctx, "delivered-old"); ok {
		t.Error("old delivered row should have been purged")
	}
}

func TestMetaRoundTrip(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if _, ok, _ := s.Meta(ctx, "k"); ok {
		t.Fatal("unset key should not be ok")
	}
	_ = s.SetMeta(ctx, "k", "v1")
	_ = s.SetMeta(ctx, "k", "v2")
	v, ok, _ := s.Meta(ctx, "k")
	if !ok || v != "v2" {
		t.Errorf("meta = %q ok=%v, want v2", v, ok)
	}
	_ = s.DeleteMeta(ctx, "k")
	if _, ok, _ := s.Meta(ctx, "k"); ok {
		t.Error("key should be gone after DeleteMeta")
	}
}

func TestAttemptsHistory(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	id := "avaya:hf:202:1:11"
	_ = s.Add(ctx, sampleVM(id, 11, time.Now()))
	_ = s.RecordAttempt(ctx, id, app.Attempt{At: time.Now(), HTTPStatus: 500, Err: "boom", NewState: app.StateRetrying, NextRetry: time.Now().Add(time.Minute)})
	_ = s.RecordAttempt(ctx, id, app.Attempt{At: time.Now(), HTTPStatus: 200, NewState: app.StateDelivered})
	attempts, err := s.Attempts(ctx, id)
	if err != nil {
		t.Fatalf("Attempts: %v", err)
	}
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
}

func TestResumeRetryingSkipsRateLimited(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	later := now.Add(10 * time.Minute)

	// a: waiting after a 500 → brought forward.
	// b: waiting after a 429 → keeps its wait.
	// c: delivered → untouched.
	for i, id := range []string{"a", "b", "c"} {
		if err := s.Add(ctx, sampleVM(id, uint32(i+1), now)); err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}
	mustRecord := func(id string, a app.Attempt) {
		t.Helper()
		if err := s.RecordAttempt(ctx, id, a); err != nil {
			t.Fatalf("RecordAttempt %s: %v", id, err)
		}
	}
	mustRecord("a", app.Attempt{At: now, HTTPStatus: 500, NewState: app.StateRetrying, NextRetry: later})
	mustRecord("b", app.Attempt{At: now, HTTPStatus: 429, NewState: app.StateRetrying, NextRetry: later})
	mustRecord("c", app.Attempt{At: now, HTTPStatus: 201, NewState: app.StateDelivered})

	n, err := s.ResumeRetrying(ctx, now)
	if err != nil {
		t.Fatalf("ResumeRetrying: %v", err)
	}
	if n != 1 {
		t.Errorf("moved %d rows, want 1", n)
	}
	due, err := s.Due(ctx, now, 10)
	if err != nil {
		t.Fatalf("Due: %v", err)
	}
	if len(due) != 1 || due[0].ExternalID != "a" {
		ids := []string{}
		for _, v := range due {
			ids = append(ids, v.ExternalID)
		}
		t.Errorf("due now = %v, want [a]", ids)
	}
}

func TestRequeueAuthFailedOnlyTouchesTokenFailures(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"tok401", "tok403", "bad422", "ok"} {
		if err := s.Add(ctx, sampleVM(id, uint32(i+1), now)); err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}
	rec := func(id string, status int, st app.State) {
		t.Helper()
		if err := s.RecordAttempt(ctx, id, app.Attempt{At: now, HTTPStatus: status, NewState: st, Err: "x"}); err != nil {
			t.Fatalf("RecordAttempt %s: %v", id, err)
		}
	}
	rec("tok401", 401, app.StateFailed)
	rec("tok403", 403, app.StateFailed)
	rec("bad422", 422, app.StateFailed)
	rec("ok", 201, app.StateDelivered)

	n, err := s.RequeueAuthFailed(ctx)
	if err != nil {
		t.Fatalf("RequeueAuthFailed: %v", err)
	}
	if n != 2 {
		t.Errorf("requeued %d, want 2", n)
	}
	want := map[string]app.State{"tok401": app.StateNew, "tok403": app.StateNew,
		"bad422": app.StateFailed, "ok": app.StateDelivered}
	for id, st := range want {
		v, ok, err := s.Get(ctx, id)
		if err != nil || !ok {
			t.Fatalf("Get %s: ok=%v err=%v", id, ok, err)
		}
		if v.State != st {
			t.Errorf("%s state = %s, want %s", id, v.State, st)
		}
	}
}

func TestPendingReadAndSetMarkedRead(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Now()
	for i, id := range []string{"avaya:hf:200:1:1", "avaya:hf:200:1:2", "porta:hf:soft:0:3"} {
		v := sampleVM(id, uint32(i+1), now)
		v.Mailbox = id // keep the (mailbox, uidvalidity, uid) index unique in this test
		_ = s.Add(ctx, v)
	}
	_ = s.RecordAttempt(ctx, "avaya:hf:200:1:1", app.Attempt{At: now, HTTPStatus: 201, NewState: app.StateDelivered})
	_ = s.RecordAttempt(ctx, "porta:hf:soft:0:3", app.Attempt{At: now, HTTPStatus: 201, NewState: app.StateDelivered})
	// avaya ...:2 stays new: never pending until delivered.

	got, err := s.PendingRead(ctx, "avaya:hf:200:", 10)
	if err != nil {
		t.Fatalf("PendingRead: %v", err)
	}
	if len(got) != 1 || got[0].ExternalID != "avaya:hf:200:1:1" {
		t.Fatalf("pending = %+v, want only the delivered avaya row", got)
	}
	if err := s.SetMarkedRead(ctx, []string{"avaya:hf:200:1:1"}, now); err != nil {
		t.Fatalf("SetMarkedRead: %v", err)
	}
	if got, _ := s.PendingRead(ctx, "avaya:hf:200:", 10); len(got) != 0 {
		t.Errorf("still pending after SetMarkedRead: %+v", got)
	}
	if got, _ := s.PendingRead(ctx, "porta:hf:soft:", 10); len(got) != 1 {
		t.Errorf("porta pending = %d, want 1 (prefixes are separate)", len(got))
	}
}

func TestMigrateAddsMarkedReadToExistingOutbox(t *testing.T) {
	dir := t.TempDir()
	// An outbox created by v1.1 (no marked_read_at column) with one row.
	old, err := sql.Open("sqlite", filepath.Join(dir, "outbox.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO messages (external_id, mailbox, uidvalidity, uid, received_at, state, first_seen_at, updated_at, delivered_at)
		VALUES ('avaya:hf:200:1:9','200',1,9,'2026-11-30T10:00:00Z','delivered','2026-11-30T10:00:00Z','2026-11-30T10:00:00Z','2026-11-30T10:00:01Z')`); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()

	s, err := Open(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Open on a v1.1 outbox: %v", err)
	}
	defer func() { _ = s.Close() }()
	got, err := s.PendingRead(context.Background(), "avaya:hf:200:", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("pending = %v err = %v, want the existing delivered row", got, err)
	}
	// Opening again must not try to add the column twice.
	_ = s.Close()
	s2, err := Open(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	_ = s2.Close()
}
