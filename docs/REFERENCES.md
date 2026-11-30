# References

The standards and vendor documents vm-relay's behaviour depends on. Code that
follows one of these carries a `Ref:` comment pointing here or to the source.

## Protocols and formats

| Topic | Reference | Used in |
| --- | --- | --- |
| IMAP: read-only `EXAMINE`, UIDs, `UIDVALIDITY`, `BODY.PEEK` | [RFC 3501](https://www.rfc-editor.org/rfc/rfc3501) §2.3.1.1, §6.3.2, §6.4.5 | `internal/avaya` |
| Message headers and dates (`-0000` = UTC) | [RFC 5322](https://www.rfc-editor.org/rfc/rfc5322) §3.2.2, §3.3 | `internal/avaya` |
| Encoded words in headers (`=?utf-8?…?=`) | [RFC 2047](https://www.rfc-editor.org/rfc/rfc2047) | `internal/avaya` (`decodeWord`) |
| MIME attachments and transfer encodings | [RFC 2045](https://www.rfc-editor.org/rfc/rfc2045), [RFC 2046](https://www.rfc-editor.org/rfc/rfc2046) | `internal/avaya` (`extractWAV`) |
| Multipart form upload | [RFC 7578](https://www.rfc-editor.org/rfc/rfc7578) | `internal/sender` |
| µ-law and A-law companding | [ITU-T G.711](https://www.itu.int/rec/T-REC-G.711) | `internal/audio` |
| WAV header / `WAVEFORMATEX` (format tags 1, 6, 7) | [Microsoft WAVEFORMATEX](https://learn.microsoft.com/en-us/windows/win32/api/mmreg/ns-mmreg-waveformatex) | `internal/audio` |

## Go and platform

| Topic | Reference | Used in |
| --- | --- | --- |
| Error wrapping | [Go blog: errors in Go 1.13](https://go.dev/blog/go1.13-errors) | `internal/apperr` |
| Structured logging | [log/slog](https://pkg.go.dev/log/slog) | `internal/logx` |
| Windows service and event log | [x/sys/windows/svc](https://pkg.go.dev/golang.org/x/sys/windows/svc) | `internal/winsvc` |
| Disk free space (Windows) | [GetDiskFreeSpaceExW](https://learn.microsoft.com/windows/win32/api/fileapi/nf-fileapi-getdiskfreespaceexw) | `internal/storage` |
| File locking (Windows) | [LockFileEx](https://learn.microsoft.com/windows/win32/api/fileapi/nf-fileapi-lockfileex) | `internal/applock` |
| IMAP client library | [emersion/go-imap v1](https://pkg.go.dev/github.com/emersion/go-imap) | `internal/avaya` |

## Avaya IP Office

| Topic | Reference |
| --- | --- |
| Voicemail Pro ports | [Avaya: Voicemail Pro ports](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeSystemMonitor/IP_Office_ports/Voicemail_pro_ports.html) |
| UMS and user voicemail settings | [Avaya: user voicemail settings](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeManager_12_3/system-configurationsettings/User_Settings/Config_forms_voicemail3.html) |
| Hunt group voicemail | [Avaya: configuring hunt group voicemail](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeVMProAdmin_12_2/mailbox-access-andcontrol/Hunt_group_voicemail/Configuring_hunt_group_voicemail.html) |

## PortaSwitch (PortaOne / Telinta)

| Topic | Reference | Used in |
| --- | --- | --- |
| Account API: `Session/login`, `Account/get_mailbox_message_list`, `get_mailbox_message_details`, `get_mailbox_message_attachment`, `set_mailbox_messages_flag` | [PortaBilling Account Interface, MR127](https://docs.portaone.com/API/mr127/AccountInterface/) ([JSON spec](https://docs.portaone.com/API/mr127/AccountInterface.json)) | `internal/porta` |
| Voicemail recording, formats, portal features | [PortaOne: Voicemail (MR127)](https://docs.portaone.com/docs/mr127-voicemail) | `internal/porta` |

## Receiving API

The Lustigman API contract is versioned with the code in
[`lustigman-api.md`](lustigman-api.md).
