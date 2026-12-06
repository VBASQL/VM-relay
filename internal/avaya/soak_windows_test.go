package avaya

import (
	"bytes"
	"context"
	"crypto/tls"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/emersion/go-imap/client"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/config"
	"github.com/vbasql/vm-relay/internal/outbox"
	"github.com/vbasql/vm-relay/internal/storage"
)

// soakUploader accepts every voicemail, like the API on a good day.
type soakUploader struct{}

func (soakUploader) Upload(context.Context, app.Voicemail, []byte) (app.Result, error) {
	return app.Result{HTTPStatus: 201}, nil
}

// processCounters is PROCESS_MEMORY_COUNTERS_EX.
type processCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

// processUsage returns this process's private bytes and open handle count, which
// include memory the Go heap does not see (the pure-Go SQLite driver allocates
// outside it).
func processUsage(t *testing.T) (privateMB float64, handles uint32) {
	t.Helper()
	k32 := syscall.NewLazyDLL("kernel32.dll")
	self, _ := syscall.GetCurrentProcess()
	var pc processCounters
	pc.cb = uint32(unsafe.Sizeof(pc))
	if r, _, err := k32.NewProc("K32GetProcessMemoryInfo").Call(uintptr(self), uintptr(unsafe.Pointer(&pc)), uintptr(pc.cb)); r == 0 {
		t.Fatalf("GetProcessMemoryInfo: %v", err)
	}
	if r, _, err := k32.NewProc("GetProcessHandleCount").Call(uintptr(self), uintptr(unsafe.Pointer(&handles))); r == 0 {
		t.Fatalf("GetProcessHandleCount: %v", err)
	}
	return float64(pc.privateUsage) / (1 << 20), handles
}

// TestSoakRelayDoesNotLeak runs the real poller for a day's worth of cycles
// against a mailbox the size of production's (about 1,150 messages, a new one
// now and then) and fails if memory, handles or goroutines keep growing.
//
// It uses the real IMAP client, SQLite outbox, audio store, harvest, send,
// mark-read and cleanup code; only the API upload is faked. Slow (minutes), so
// it runs only with VMR_SOAK=1:
//
//	VMR_SOAK=1 go test -run TestSoakRelayDoesNotLeak -v -timeout 60m ./internal/avaya
func TestSoakRelayDoesNotLeak(t *testing.T) {
	if os.Getenv("VMR_SOAK") == "" {
		t.Skip("set VMR_SOAK=1 to run the soak test")
	}
	cycles := 2880 // one day at POLL_SECONDS=30
	if n, err := strconv.Atoi(os.Getenv("VMR_SOAK_CYCLES")); err == nil && n > 0 {
		cycles = n
	}
	const mailboxSize = 1150

	addr, stop := startServer(t)
	defer stop()
	seed, err := client.Dial(addr)
	if err != nil {
		t.Fatalf("seed dial: %v", err)
	}
	defer func() { _ = seed.Logout() }()
	if err := seed.Login("username", "password"); err != nil {
		t.Fatalf("seed login: %v", err)
	}
	raw := buildMessage("Caller (8455350244)", "Voicemail", "Fri, 27 Nov 2026 10:15:00 -0500")
	appendOne := func() {
		if err := seed.Append("INBOX", nil, time.Now(), bytes.NewBuffer(raw)); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	for i := 0; i < mailboxSize; i++ {
		appendOne()
	}

	log := testLogger()
	src, err := NewIMAPSource(
		config.IMAP{Host: "127.0.0.1", Port: 143, User: "username", Password: "password", Timeout: 30 * time.Second},
		log, WithDialer(func(string, *tls.Config) (*client.Client, error) { return client.Dial(addr) }), WithTLSConfig(&tls.Config{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()

	dir := t.TempDir()
	box, err := outbox.Open(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = box.Close() }()
	audio, err := storage.NewDiskStore(dir+"/audio", log)
	if err != nil {
		t.Fatal(err)
	}
	clock := app.SystemClock{}
	relay := app.NewRelay(
		[]app.Source{{Kind: app.SourceAvaya, Label: "200", Mail: src}},
		box, soakUploader{}, audio, storage.NewDisk(), clock, app.NewAlertSet(clock, nil), log,
		app.Settings{
			SiteName: "soak", MaxSendsPerMin: 600, SendEnabled: true, MarkRead: true,
			Cutover: app.CutoverPolicy{Mode: app.CutoverNewOnly}, RetryGiveUp: 24 * time.Hour,
			AudioKeep: 7 * 24 * time.Hour, AudioMaxBytes: 3 << 30, HistoryKeep: 90 * 24 * time.Hour,
			AlertNoSuccess: 15 * time.Minute,
		}, dir)

	ctx := context.Background()
	type sample struct {
		cycle      int
		heapMB     float64
		privateMB  float64
		handles    uint32
		goroutines int
	}
	measure := func(cycle int) sample {
		runtime.GC()
		debug.FreeOSMemory()
		time.Sleep(200 * time.Millisecond) // let closed connections' goroutines exit
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		priv, h := processUsage(t)
		s := sample{cycle, float64(ms.HeapInuse) / (1 << 20), priv, h, runtime.NumGoroutine()}
		t.Logf("cycle %5d: Go heap %6.1f MB   private %6.1f MB   handles %4d   goroutines %3d", s.cycle, s.heapMB, s.privateMB, s.handles, s.goroutines)
		return s
	}

	start := time.Now()
	var samples []sample
	step := cycles / 12
	if step < 1 {
		step = 1
	}
	for i := 1; i <= cycles; i++ {
		if i%40 == 0 {
			appendOne() // a new voicemail: fetched, saved, "sent", marked read
		}
		if err := relay.RunCycle(ctx, int64(i)); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if i == 1 || i%step == 0 {
			samples = append(samples, measure(i))
		}
	}
	t.Logf("%d cycles in %s (%.0f ms per cycle)", cycles, time.Since(start).Round(time.Second), float64(time.Since(start).Milliseconds())/float64(cycles))

	// Compare the steady state early on (after warm-up) with the end. The new
	// voicemails legitimately add outbox rows, so allow modest growth.
	early, last := samples[len(samples)/4], samples[len(samples)-1]
	if d := last.privateMB - early.privateMB; d > 40 {
		t.Errorf("private memory grew %.1f MB between cycle %d and %d: a leak", d, early.cycle, last.cycle)
	}
	if d := int(last.handles) - int(early.handles); d > 50 {
		t.Errorf("handles grew by %d between cycle %d and %d: a leak", d, early.cycle, last.cycle)
	}
	if d := last.goroutines - early.goroutines; d > 10 {
		t.Errorf("goroutines grew by %d between cycle %d and %d: a leak", d, early.cycle, last.cycle)
	}
}
