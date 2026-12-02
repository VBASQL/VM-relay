package porta

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/audio"
	"github.com/vbasql/vm-relay/internal/callerid"
	"github.com/vbasql/vm-relay/internal/config"
)

// API methods used. Ref: PortaBilling Account Interface, MR127.
const (
	methodList       = "Account/get_mailbox_message_list"
	methodDetails    = "Account/get_mailbox_message_details"
	methodAttachment = "Account/get_mailbox_message_attachment"
	methodSetFlag    = "Account/set_mailbox_messages_flag"
)

// deliveryDateLayout is delivery_date's documented format,
// "dd-mmm-yyyy hh:mm:ss +hhmm", e.g. "27-Nov-2026 10:15:00 +0200".
const deliveryDateLayout = "02-Jan-2006 15:04:05 -0700"

// Source is the PortaSwitch voicemail source. It implements app.MailSource.
type Source struct {
	c   *client
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	last  map[uint32]listItem // the latest snapshot, so Fetch knows each message's list data
	faxes map[uint32]bool     // messages found to be faxes; left out of later snapshots
}

// Option customises a Source, used by tests.
type Option func(*sourceOptions)

type sourceOptions struct {
	rt  http.RoundTripper
	now func() time.Time
}

// WithTransport overrides the HTTP transport (tests point it at httptest).
func WithTransport(rt http.RoundTripper) Option { return func(o *sourceOptions) { o.rt = rt } }

// WithClock overrides the clock used for token expiry and missing dates (tests).
func WithClock(now func() time.Time) Option { return func(o *sourceOptions) { o.now = now } }

// NewSource builds the source. Nothing is contacted until the first Snapshot.
func NewSource(cfg config.Porta, log *slog.Logger, opts ...Option) *Source {
	o := sourceOptions{rt: http.DefaultTransport, now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	return &Source{c: newClient(cfg, o.rt, o.now), log: log, now: o.now,
		last: map[uint32]listItem{}, faxes: map[uint32]bool{}}
}

// listItem is one entry of get_mailbox_message_list. Releases differ: MR127
// documents from/to/flags/duration/fax_pages here, but the Telinta switch
// tested on 2026-11-30 returns only message_uid, delivery_date and size, so
// every field but the uid is optional and details fill the gaps.
type listItem struct {
	UID          flexInt         `json:"message_uid"`
	From         string          `json:"from"`
	To           string          `json:"to"`
	DeliveryDate string          `json:"delivery_date"`
	Flags        json.RawMessage `json:"flags"`
	SizeKB       flexInt         `json:"size"`
	Duration     *float64        `json:"voicemail_duration"` // voicemail only
	FaxPages     *flexInt        `json:"fax_pages"`          // fax only
}

type listResponse struct {
	Messages []listItem `json:"messages"`
}

// bodyStructure describes one attachment in get_mailbox_message_details.
type bodyStructure struct {
	FileName string `json:"file_name"`
	Type     string `json:"bodytype"`
	Subtype  string `json:"bodysubtype"`
}

type detailsResponse struct {
	From         string          `json:"from"`
	To           string          `json:"to"`
	Subject      string          `json:"subject"`
	DeliveryDate string          `json:"delivery_date"`
	Flags        json.RawMessage `json:"flags"` // absent on the Telinta release tested
	Bodies       []bodyStructure `json:"body_structures"`
}

// Snapshot lists the mailbox and returns every voicemail's UID, ascending.
// Faxes in the same mailbox are left out. UIDValidity is 0: the API has none.
func (s *Source) Snapshot(ctx context.Context) (app.Snapshot, error) {
	const op = "porta.Snapshot"
	var lr listResponse
	if err := s.c.call(ctx, methodList, map[string]any{}, &lr); err != nil {
		return app.Snapshot{}, apperr.Wrap(op, err)
	}

	items := make(map[uint32]listItem, len(lr.Messages))
	uids := make([]uint32, 0, len(lr.Messages))
	faxes, bad := 0, 0
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range lr.Messages {
		uid, ok := m.UID.uint32()
		if !ok {
			// Cannot be keyed, so cannot be tracked; warn rather than fail the
			// whole mailbox over one odd entry.
			bad++
			continue
		}
		if m.FaxPages != nil || s.faxes[uid] {
			faxes++
			continue
		}
		items[uid] = m
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	if bad > 0 {
		s.log.Warn("porta: messages with an unusable message_uid ignored", "count", bad)
	}
	s.log.Debug("porta mailbox listed", "voicemails", len(uids), "faxes_ignored", faxes)
	s.last = items
	return app.Snapshot{UIDValidity: 0, UIDs: uids}, nil
}

// Fetch downloads one voicemail's audio as WAV and builds the RawMessage. It
// never leaves an unheard message marked heard (see restoreUnheard).
func (s *Source) Fetch(ctx context.Context, uid uint32) (app.RawMessage, error) {
	op := fmt.Sprintf("porta.Fetch uid %d", uid)
	s.mu.Lock()
	item, ok := s.last[uid]
	s.mu.Unlock()
	if !ok {
		return app.RawMessage{}, apperr.New(apperr.Retryable, op, fmt.Errorf("not in the latest message list"))
	}

	var det detailsResponse
	if err := s.c.call(ctx, methodDetails, map[string]any{"message_uid": uid}, &det); err != nil {
		return app.RawMessage{}, apperr.Wrap(op, err)
	}
	att, ok := audioAttachment(det.Bodies)
	if !ok {
		if len(det.Bodies) > 0 {
			// Attachments but no audio: a fax in the shared mailbox. Remember it
			// so later snapshots leave it out instead of failing every cycle.
			s.mu.Lock()
			s.faxes[uid] = true
			s.mu.Unlock()
			return app.RawMessage{}, apperr.New(apperr.Permanent, op,
				fmt.Errorf("no audio attachment (%s): treated as a fax and ignored from now on", bodyList(det.Bodies)))
		}
		return app.RawMessage{}, apperr.New(apperr.Permanent, op, fmt.Errorf("message has no attachments"))
	}

	// Heard state before the download. Only a release that reports flags can
	// tell us; without them we never touch flags, because blindly clearing
	// \Seen could turn a light back on for a message someone already heard.
	flags := det.Flags
	if !flagsReported(flags) {
		flags = item.Flags
	}
	checkHeard := flagsReported(flags) && !hasSeen(flags)

	body, ctype, err := s.c.download(ctx, methodAttachment,
		map[string]any{"message_uid": uid, "file_name": att.FileName, "format": "wav"})
	if err != nil {
		return app.RawMessage{}, apperr.Wrap(op, err)
	}
	// Right after the download, whatever happens next: if the server marked the
	// message heard, set it back now, even if the audio then turns out unusable.
	if checkHeard {
		s.restoreUnheard(ctx, uid)
	} else if !flagsReported(flags) {
		s.log.Debug("porta: server reports no message flags; heard state not checked", "uid", uid)
	}

	wav, err := toWAV(body)
	if err != nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op,
			fmt.Errorf("attachment %q (Content-Type %q, %d bytes): %w", att.FileName, ctype, len(body), err))
	}
	info, aerr := audio.Parse(wav)
	if aerr != nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op,
			fmt.Errorf("attachment %q is not usable audio: %w", att.FileName, aerr))
	}

	from, to, date := firstNonEmpty(det.From, item.From), firstNonEmpty(det.To, item.To),
		firstNonEmpty(det.DeliveryDate, item.DeliveryDate)
	name, number := callerid.Parse(from, det.Subject)
	if number != "" && strings.Contains(name, number) {
		// PortaSIP writes "Caller #2633826458" when it has no caller name: that
		// is the number again, not a name.
		name = ""
	}
	number = withCountryCode(number)
	received, dateOK := parseDeliveryDate(date)
	if !dateOK {
		received = s.now()
	}
	duration := int(info.Duration.Seconds())
	if item.Duration != nil && *item.Duration > 0 {
		duration = int(math.Round(*item.Duration))
	}

	return app.RawMessage{
		UID:             uid,
		ReceivedAt:      received,
		CallerName:      name,
		CallerNumber:    number,
		DurationSeconds: duration,
		AudioFilename:   wavName(att.FileName),
		AudioFormat:     info.FormatName(),
		WAV:             wav,
		RawHeaders: describe(uid, header{from: from, to: to, subject: det.Subject, date: date,
			dateOK: dateOK, flags: flags, sizeKB: int64(item.SizeKB)}, att),
	}, nil
}

// restoreUnheard re-reads a message's flags after its download and, if the
// server marked it heard, marks it unheard again so the phone's message light
// stays on. Failures are warned, not returned: the voicemail itself was
// fetched fine, and failing here would only fetch it again.
func (s *Source) restoreUnheard(ctx context.Context, uid uint32) {
	var det detailsResponse
	if err := s.c.call(ctx, methodDetails, map[string]any{"message_uid": uid}, &det); err != nil {
		s.log.Warn("porta: could not re-check heard flag after download", "uid", uid, "err", err.Error())
		return
	}
	if !hasSeen(det.Flags) {
		return
	}
	params := map[string]any{"action": "remove_flag", "flag": "Seen", "message_uids": []uint32{uid}}
	if err := s.c.call(ctx, methodSetFlag, params, nil); err != nil {
		s.log.Warn("porta: download marked the voicemail heard and it could not be set back to unheard",
			"uid", uid, "err", err.Error())
		return
	}
	s.log.Info("porta: download marked the voicemail heard; set back to unheard", "uid", uid)
}

// MarkRead marks delivered voicemails read (Account/set_mailbox_messages_flag,
// set_flag Seen), so the switch's housekeeping can clear them. validity is
// always 0 for PortaSwitch, which has no UIDVALIDITY; anything else means the
// rows are not this source's and nothing is marked.
func (s *Source) MarkRead(ctx context.Context, validity uint32, uids []uint32) error {
	const op = "porta.MarkRead"
	if len(uids) == 0 {
		return nil
	}
	if validity != 0 {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("UIDVALIDITY %d given; PortaSwitch has none", validity))
	}
	params := map[string]any{"action": "set_flag", "flag": "Seen", "message_uids": uids}
	if err := s.c.call(ctx, methodSetFlag, params, nil); err != nil {
		return apperr.Wrap(fmt.Sprintf("%s: %d message(s)", op, len(uids)), err)
	}
	return nil
}

// Close ends the API session, best effort.
func (s *Source) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.c.logout(ctx); err != nil {
		s.log.Debug("porta logout error", "err", err.Error())
	}
	return nil
}

// toWAV returns the attachment as WAV. PortaSIP stores voicemail as Sun AU and,
// on the Telinta switch tested 2026-11-30, returns AU even with format=wav, so
// AU is re-wrapped as WAV here. Anything else (e.g. MP3) is rejected.
func toWAV(body []byte) ([]byte, error) {
	if audio.IsAU(body) {
		return audio.AUToWAV(body)
	}
	if _, err := audio.Parse(body); err != nil {
		return nil, fmt.Errorf("neither WAV nor AU audio: %w", err)
	}
	return body, nil
}

// audioAttachment picks the voicemail's audio. PortaSIP attaches the same
// recording more than once (e.g. .au and .g729); prefer what we can convert.
func audioAttachment(bodies []bodyStructure) (bodyStructure, bool) {
	rank := func(b bodyStructure) int {
		switch strings.ToLower(path.Ext(b.FileName)) {
		case ".wav":
			return 1
		case ".au", ".snd":
			return 2
		}
		if strings.EqualFold(b.Type, "audio") {
			return 3 // e.g. .g729 or .mp3: fetched as WAV if the server converts
		}
		return 0
	}
	best, bestRank := bodyStructure{}, 0
	for _, b := range bodies {
		if b.FileName == "" {
			continue
		}
		if r := rank(b); r > 0 && (bestRank == 0 || r < bestRank) {
			best, bestRank = b, r
		}
	}
	return best, bestRank > 0
}

// bodyList names the attachments for an error message.
func bodyList(bodies []bodyStructure) string {
	parts := make([]string, 0, len(bodies))
	for _, b := range bodies {
		parts = append(parts, fmt.Sprintf("%s %s/%s", b.FileName, b.Type, b.Subtype))
	}
	return strings.Join(parts, ", ")
}

// flagsReported reports whether the server sent a flags value at all.
func flagsReported(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return t != "" && t != "null"
}

// withCountryCode adds the leading 1 to a 10-digit North American number, so a
// caller looks the same from both sources: Telinta sends "2633826458" where
// Avaya sends "12633826458" for the same phone. Only a plain NANP number (area
// code 2-9xx) is changed; anything else is returned as received.
func withCountryCode(number string) string {
	if len(number) != 10 || number[0] < '2' || number[0] > '9' {
		return number
	}
	for _, c := range number {
		if c < '0' || c > '9' {
			return number
		}
	}
	return "1" + number
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// hasSeen reports whether a flags value contains \Seen. The docs give the
// possible values ('\Seen', '\Answered', '\Flagged') but not the JSON shape, so
// both an array of strings and a single string are accepted.
func hasSeen(raw json.RawMessage) bool {
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		var one string
		if err := json.Unmarshal(raw, &one); err != nil {
			return false
		}
		list = strings.Fields(strings.ReplaceAll(one, ",", " "))
	}
	for _, f := range list {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(f), `\`), "Seen") {
			return true
		}
	}
	return false
}

// parseDeliveryDate reads delivery_date, also accepting the API's general
// datetime format ('YYYY-MM-DD HH24:MI:SS', UTC) in case a release uses it.
func parseDeliveryDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(deliveryDateLayout, s); err == nil {
		return t, true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// wavName gives the stored audio a .wav name, since we always ask for WAV.
func wavName(name string) string {
	base := strings.TrimSuffix(path.Base(name), path.Ext(name))
	if base == "" || base == "." || base == "/" {
		return "voicemail.wav"
	}
	return base + ".wav"
}

// header is what the UI's message-details page shows about a message.
type header struct {
	from, to, subject, date string
	dateOK                  bool
	flags                   json.RawMessage
	sizeKB                  int64
}

// describe builds the text shown on the UI's message-details page.
func describe(uid uint32, h header, att bodyStructure) string {
	var b strings.Builder
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	line("Source", "PortaSwitch (PortaBilling API)")
	line("Message-UID", strconv.FormatUint(uint64(uid), 10))
	line("From", h.from)
	line("To", h.to)
	line("Subject", h.subject)
	date := h.date
	if !h.dateOK {
		date += " (unreadable; first-seen time used)"
	}
	line("Delivery-Date", date)
	if flagsReported(h.flags) {
		line("Flags", strings.TrimSpace(string(h.flags)))
	}
	if h.sizeKB > 0 {
		line("Size-KB", strconv.FormatInt(h.sizeKB, 10))
	}
	line("Attachment", fmt.Sprintf("%s (%s/%s)", att.FileName, att.Type, att.Subtype))
	return b.String()
}

// flexInt accepts a JSON number or a numeric string, since PortaBilling
// releases differ in how they encode ids.
type flexInt int64

// UnmarshalJSON implements json.Unmarshaler.
func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("not a number: %s", s)
	}
	*f = flexInt(n)
	return nil
}

func (f flexInt) uint32() (uint32, bool) {
	if f <= 0 || f > math.MaxUint32 {
		return 0, false
	}
	return uint32(f), true
}

// ensure Source satisfies the port.
var _ app.MailSource = (*Source)(nil)
