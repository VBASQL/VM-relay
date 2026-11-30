package callerid

import "testing"

func TestParseFormats(t *testing.T) {
	cases := []struct {
		name       string
		from       string
		subject    string
		wantName   string
		wantNumber string
	}{
		{"avaya name (number)", "Moshe Cohen (8455350244)", "Voicemail", "Moshe Cohen", "8455350244"},
		{"number with punctuation", "Caller (845-535-0244)", "VM", "Caller", "8455350244"},
		{"bare number", "8455350244", "VM", "", "8455350244"},
		{"angle address digits", `"Front Desk" <202@ipo.local>`, "VM", "Front Desk", "202"},
		{"withheld falls to subject", "Unknown", "Missed call from 18005551212", "Unknown", "18005551212"},
		{"fully withheld", "Withheld", "No caller id", "Withheld", ""},
		// Real Voicemail Pro 11.1 layout (numbers scrubbed to 555): the whole From
		// is one base64 encoded word whose text is itself quoted.
		{"avaya encoded bare number", "=?utf-8?B?IjE4NDU1NTUwMTAwIg==?=",
			"Voicemail Message (18455550100 > Joel) 18455550100", "", "18455550100"},
		{"avaya encoded name (number)", "=?utf-8?B?IldJUkVMRVNTIENBTExFUiAoMTg0NTU1NTAxMDEpIg==?=",
			"Voicemail Message (18455550101 > Joel) 18455550101", "WIRELESS CALLER", "18455550101"},
		{"quoted name (number) in display", `"Moshe Cohen (8455350244)" <8455350244@ipo.local>`, "VM",
			"Moshe Cohen", "8455350244"},
		{"quoted number as display", `"8455350244" <8455350244@ipo.local>`, "VM", "", "8455350244"},
		{"carrier padding collapsed", "MONTREAL     PQ (12635550102)", "VM", "MONTREAL PQ", "12635550102"},
		// PortaSwitch voicemail From headers (the "from" field of
		// Account/get_mailbox_message_list is the message's From header).
		{"porta sip uri digits", `"John Smith" <12125550100@sip.example.net>`, "Voice Message", "John Smith", "12125550100"},
		{"porta number as display", `"12125550100" <12125550100@sip.example.net>`, "Voice Message", "", "12125550100"},
		{"porta anonymous", `"Anonymous" <anonymous@anonymous.invalid>`, "Voice Message", "Anonymous", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name, number := Parse(c.from, c.subject)
			if name != c.wantName {
				t.Errorf("name = %q, want %q", name, c.wantName)
			}
			if number != c.wantNumber {
				t.Errorf("number = %q, want %q", number, c.wantNumber)
			}
		})
	}
}
