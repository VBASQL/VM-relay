package app

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// fakeClock is a controllable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fakeSource is a scripted MailSource.
type fakeSource struct {
	snap     Snapshot
	messages map[uint32]RawMessage
	snapErr  error
	fetchErr error

	markErr error
	marked  []uint32 // every UID MarkRead was asked to mark, in order
}

func (f *fakeSource) MarkRead(_ context.Context, validity uint32, uids []uint32) error {
	if f.markErr != nil {
		return f.markErr
	}
	if validity != f.snap.UIDValidity {
		return apperr.New(apperr.Integrity, "fake.MarkRead", errors.New("uidvalidity changed"))
	}
	f.marked = append(f.marked, uids...)
	return nil
}

func (f *fakeSource) Snapshot(context.Context) (Snapshot, error) {
	return f.snap, f.snapErr
}

func (f *fakeSource) Fetch(_ context.Context, uid uint32) (RawMessage, error) {
	if f.fetchErr != nil {
		return RawMessage{}, f.fetchErr
	}
	m, ok := f.messages[uid]
	if !ok {
		return RawMessage{}, context.Canceled
	}
	return m, nil
}

// fakeUploader returns scripted results and records the external_ids it saw.
type fakeUploader struct {
	mu     sync.Mutex
	script func(v Voicemail, call int) (Result, error)
	seen   []string
	calls  int
}

func (u *fakeUploader) Upload(_ context.Context, v Voicemail, _ []byte) (Result, error) {
	u.mu.Lock()
	u.calls++
	call := u.calls
	u.seen = append(u.seen, v.ExternalID)
	u.mu.Unlock()
	if u.script == nil {
		return Result{HTTPStatus: 200}, nil
	}
	return u.script(v, call)
}

func (u *fakeUploader) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// fakeAudio is an in-memory AudioStore.
type fakeAudio struct {
	mu    sync.Mutex
	files map[string][]byte
	times map[string]time.Time
}

func newFakeAudio() *fakeAudio {
	return &fakeAudio{files: map[string][]byte{}, times: map[string]time.Time{}}
}

func (a *fakeAudio) Save(id string, wav []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files[id] = wav
	if _, ok := a.times[id]; !ok {
		a.times[id] = time.Now()
	}
	return nil
}

func (a *fakeAudio) Load(id string) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.files[id]
	if !ok {
		return nil, context.Canceled
	}
	return b, nil
}

func (a *fakeAudio) Delete(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.files, id)
	delete(a.times, id)
	return nil
}

func (a *fakeAudio) Exists(id string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.files[id]
	return ok, nil
}

func (a *fakeAudio) List() ([]StoredAudio, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []StoredAudio
	for id, b := range a.files {
		out = append(out, StoredAudio{ID: id, Bytes: int64(len(b)), ModTime: a.times[id]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (a *fakeAudio) FolderBytes() (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var total int64
	for _, b := range a.files {
		total += int64(len(b))
	}
	return total, nil
}

// fakeDisk reports a fixed free-space value.
type fakeDisk struct{ free int64 }

func (d fakeDisk) FreeBytes(string) (int64, error) { return d.free, nil }

// fakeOutbox is an in-memory Outbox used for cycle tests (the real SQLite store
// is tested in its own package). Add is idempotent, like the real one.
type fakeOutbox struct {
	mu       sync.Mutex
	msgs     map[string]*Voicemail
	attempts map[string][]Attempt
	meta     map[string]string

	markedRead map[string]bool
}

func newFakeOutbox() *fakeOutbox {
	return &fakeOutbox{msgs: map[string]*Voicemail{}, attempts: map[string][]Attempt{}, meta: map[string]string{},
		markedRead: map[string]bool{}}
}

func (o *fakeOutbox) Known(_ context.Context, mailbox string, validity, uid uint32) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, v := range o.msgs {
		if v.Mailbox == mailbox && v.UIDValidity == validity && v.UID == uid {
			return true, nil
		}
	}
	return false, nil
}

func (o *fakeOutbox) Add(_ context.Context, v Voicemail) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.msgs[v.ExternalID]; ok {
		return nil // idempotent
	}
	cp := v
	o.msgs[v.ExternalID] = &cp
	return nil
}

func (o *fakeOutbox) Due(_ context.Context, now time.Time, limit int) ([]Voicemail, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []Voicemail
	for _, v := range o.msgs {
		if v.State == StateNew || (v.State == StateRetrying && !v.NextRetryAt.IsZero() && !v.NextRetryAt.After(now)) {
			out = append(out, *v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReceivedAt.Before(out[j].ReceivedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (o *fakeOutbox) RecordAttempt(_ context.Context, id string, a Attempt) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	v, ok := o.msgs[id]
	if !ok {
		return context.Canceled
	}
	o.attempts[id] = append(o.attempts[id], a)
	v.Attempts++
	v.State = a.NewState
	v.NextRetryAt = a.NextRetry
	v.LastError = a.Err
	if a.NewState == StateDelivered {
		v.DeliveredAt = a.At
	}
	return nil
}

func (o *fakeOutbox) ResumeRetrying(_ context.Context, now time.Time) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for id, v := range o.msgs {
		if v.State != StateRetrying || !v.NextRetryAt.After(now) {
			continue
		}
		if at := o.attempts[id]; len(at) > 0 && at[len(at)-1].HTTPStatus == 429 {
			continue
		}
		v.NextRetryAt = now
		n++
	}
	return n, nil
}

func (o *fakeOutbox) Get(_ context.Context, id string) (Voicemail, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v, ok := o.msgs[id]
	if !ok {
		return Voicemail{}, false, nil
	}
	return *v, true, nil
}

func (o *fakeOutbox) LastSuccess(context.Context) (time.Time, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var last time.Time
	var ok bool
	for _, v := range o.msgs {
		if v.State == StateDelivered && v.DeliveredAt.After(last) {
			last, ok = v.DeliveredAt, true
		}
	}
	return last, ok, nil
}

func (o *fakeOutbox) CountState(_ context.Context, state State) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, v := range o.msgs {
		if v.State == state {
			n++
		}
	}
	return n, nil
}

func (o *fakeOutbox) DeliveryInfo(_ context.Context, ids []string) (map[string]DeliveryInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := map[string]DeliveryInfo{}
	for _, id := range ids {
		if v, ok := o.msgs[id]; ok {
			out[id] = DeliveryInfo{State: v.State, DeliveredAt: v.DeliveredAt}
		}
	}
	return out, nil
}

func (o *fakeOutbox) PurgeCandidates(_ context.Context, before time.Time, limit int) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var ids []string
	for id, v := range o.msgs {
		finished := v.State == StateDelivered || v.State == StateFailed || v.State == StateSkipped
		if finished && !v.UpdatedAt.IsZero() && v.UpdatedAt.Before(before) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func (o *fakeOutbox) DeleteHistory(_ context.Context, ids []string) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, id := range ids {
		if v, ok := o.msgs[id]; ok && v.State != StateNew && v.State != StateRetrying {
			delete(o.msgs, id)
			n++
		}
	}
	return n, nil
}

func (o *fakeOutbox) PendingRead(_ context.Context, prefix string, limit int) ([]Voicemail, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []Voicemail
	for id, v := range o.msgs {
		if v.State == StateDelivered && !o.markedRead[id] && strings.HasPrefix(id, prefix) {
			out = append(out, *v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExternalID < out[j].ExternalID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (o *fakeOutbox) SetMarkedRead(_ context.Context, ids []string, _ time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, id := range ids {
		o.markedRead[id] = true
	}
	return nil
}

func (o *fakeOutbox) Meta(_ context.Context, key string) (string, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v, ok := o.meta[key]
	return v, ok, nil
}

func (o *fakeOutbox) SetMeta(_ context.Context, key, value string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.meta[key] = value
	return nil
}

func (o *fakeOutbox) DeleteMeta(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.meta, key)
	return nil
}

func (o *fakeOutbox) Requeue(_ context.Context, id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if v, ok := o.msgs[id]; ok {
		v.State = StateNew
		v.NextRetryAt = time.Time{}
		v.LastError = ""
	}
	return nil
}

func (o *fakeOutbox) RequeueAuthFailed(context.Context) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for id, v := range o.msgs {
		at := o.attempts[id]
		if v.State != StateFailed || len(at) == 0 {
			continue
		}
		if s := at[len(at)-1].HTTPStatus; s == 401 || s == 403 {
			v.State = StateNew
			v.NextRetryAt = time.Time{}
			v.LastError = ""
			n++
		}
	}
	return n, nil
}

func (o *fakeOutbox) MarkSkipped(_ context.Context, id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if v, ok := o.msgs[id]; ok {
		v.State = StateSkipped
	}
	return nil
}
