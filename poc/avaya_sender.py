#!/usr/bin/env python3
import argparse, base64, datetime as dt, getpass, imaplib, io, json, os, re, sqlite3, ssl, urllib.request, urllib.error, wave
from email import policy
from email.parser import BytesParser
from email.utils import parsedate_to_datetime
from pathlib import Path

ENDPOINT = 'https://voicemail-portal.mosaict.com/api/v1/voicemails'

def payload_for(msg, external_id, mailbox):
    sender = str(msg.get('From', '')).strip().strip('"')
    subject = str(msg.get('Subject', ''))
    match = re.fullmatch(r'(.*?)\s*\((\+?[\d .-]+)\)', sender)
    if match:
        name, number = match.groups()
        number = re.sub(r'[^\d+]', '', number)
    elif re.fullmatch(r'\+?\d+', sender):
        name, number = None, sender
    else:
        name = sender or None
        match = re.search(r'(\+?\d{7,16})\s*$', subject)
        number = match.group(1) if match else None
    raw_date = str(msg.get('Date', ''))
    date = parsedate_to_datetime(raw_date)
    if date.tzinfo is None:
        if not re.search(r'-0000\s*$', raw_date):
            raise ValueError('Missing timezone in message Date')
        date = date.replace(tzinfo=dt.timezone.utc)
    for part in msg.walk():
        filename = part.get_filename() or 'message.wav'
        if part.get_content_type() in ('audio/wav','audio/x-wav','audio/wave') or (part.get_filename() and filename.lower().endswith('.wav')):
            audio = part.get_payload(decode=True)
            if audio: break
    else: raise ValueError('No WAV attachment')
    if len(audio) > 20_000_000: raise ValueError('Audio exceeds 20 MB')
    duration = None
    try:
        with wave.open(io.BytesIO(audio), 'rb') as w:
            duration = round(w.getnframes()/w.getframerate())
    except (wave.Error, EOFError, ValueError, OSError): pass
    result = dict(external_id=external_id, received_at=date.isoformat(timespec='seconds'), caller_number=number, caller_name=name, mailbox=mailbox, duration_seconds=duration, audio_filename=os.path.basename(filename.replace('\\','/')), audio_base64=base64.b64encode(audio).decode('ascii'))
    return {k:v for k,v in result.items() if v is not None}, len(audio)

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs): return None

def main():
    p = argparse.ArgumentParser(description='Read-only Avaya voicemail sender; dry run by default')
    p.add_argument('--host', default='10.10.47.201'); p.add_argument('--port', type=int, default=993)
    p.add_argument('--user', default='202'); p.add_argument('--mailbox'); p.add_argument('--limit', type=int, default=5)
    p.add_argument('--uid', help='Select one specific IMAP UID'); p.add_argument('--send', action='store_true')
    p.add_argument('--db', default=str(Path(__file__).with_name('delivered.sqlite3')))
    a = p.parse_args()
    if not 1 <= a.limit <= 1000 or (a.uid and not re.fullmatch(r'[1-9][0-9]*',a.uid)): p.error('Invalid limit or UID')
    if a.send and not a.uid: p.error('Live test requires --uid of an authorized disposable message')
    password = getpass.getpass('Avaya voicemail code: ')
    token = (os.getenv('VOICEMAIL_POST_TOKEN') or getpass.getpass('API bearer token: ')).strip() if a.send else ''
    if a.send and not token: p.error('Missing token')
    db = sqlite3.connect(a.db)
    db.execute('CREATE TABLE IF NOT EXISTS delivered (external_id TEXT PRIMARY KEY, delivered_utc TEXT NOT NULL, http_status INTEGER NOT NULL)'); db.commit()
    conn = None; failed = False
    try:
        conn = imaplib.IMAP4_SSL(a.host,a.port,ssl_context=ssl.create_default_context(),timeout=20)
        conn.login(a.user,password)
        typ,_ = conn.select('Inbox',readonly=True)
        if typ != 'OK': raise RuntimeError('Cannot open inbox')
        _, v = conn.response('UIDVALIDITY')
        if not v or not v[0] or not v[0].isdigit(): raise RuntimeError('Missing UIDVALIDITY')
        validity = v[0].decode()
        typ, data = conn.uid('SEARCH',None,'ALL')
        if typ != 'OK': raise RuntimeError('SEARCH failed')
        ids = data[0].decode().split()
        print(f'Connected: {len(ids)} messages; UIDVALIDITY={validity}')
        if a.uid and a.uid not in ids: raise RuntimeError('Requested UID not present')
        count = 0
        for uid in ([a.uid] if a.uid else ids):
            key = f'avaya:{a.host}:{a.user}:{validity}:{uid}'
            if db.execute('SELECT 1 FROM delivered WHERE external_id=?',(key,)).fetchone(): continue
            if count >= a.limit: break
            count += 1
            try:
                typ, data = conn.uid('FETCH',uid,'(BODY.PEEK[])')
                if typ != 'OK': raise RuntimeError('FETCH failed')
                raw = next((x[1] for x in data if isinstance(x,tuple)),None)
                if not raw: raise RuntimeError('Empty FETCH')
                payload, size = payload_for(BytesParser(policy=policy.default).parsebytes(raw),key,a.mailbox or a.user)
                print('UID',uid,json.dumps({k:v for k,v in payload.items() if k!='audio_base64'},ensure_ascii=True),f'Audio bytes={size}')
                if not a.send: print('DRY RUN: no POST'); continue
                if input(f'Type SEND {uid} to submit this recording: ') != f'SEND {uid}': print('Canceled'); break
                req = urllib.request.Request(ENDPOINT,data=json.dumps(payload).encode(),headers={'Authorization':'Bearer '+token,'Content-Type':'application/json','Accept':'application/json'},method='POST')
                opener = urllib.request.build_opener(NoRedirect(),urllib.request.HTTPSHandler(context=ssl.create_default_context()))
                with opener.open(req,timeout=30) as response:
                    status = response.status
                    if not 200 <= status < 300: raise RuntimeError(f'HTTP {status}')
                db.execute('INSERT INTO delivered VALUES (?,?,?)',(key,dt.datetime.now(dt.timezone.utc).isoformat(),status)); db.commit()
                print(f'SENT: HTTP {status}')
            except Exception as exc:
                failed = True
                print(f'UID {uid}: FAILED: {type(exc).__name__}: {exc}')
        print('Finished. No voicemail flags or files changed.')
    finally:
        if conn:
            try: conn.logout()
            except Exception: pass
        db.close()
    return int(failed)

if __name__ == '__main__':
    try: raise SystemExit(main())
    except (OSError, RuntimeError, imaplib.IMAP4.error) as exc:
        print('FAILED:',exc); raise SystemExit(1)
