# Wire protocol

A controller reaches a host's engine over the EasyTier data plane: TCP to the host's virtual IPv4
address, port 47310 ([networking.md](networking.md)), or, connecting by address, plain TCP to the
host's own address (port 47310 unless given). Neither path is trusted, so the session is
authenticated and encrypted end to end on top of it, the same on both. The protocol version is 10 (2 added the AI and clipboard messages, 3 the session actions, 4 the scan-code key event of the keyboard modes and files on the clipboard, 5 asking without a password, 6 the host's one AI record and the shared draft, 7 the codec offer and the viewer's codec, and the host's encode time in its stats, 8 the frame acknowledgements and the encoder in the stream description, 9 the host's sound, 10 the `hear-sound` permission and 10 ms sound packets).

## Framing

Every frame is a 2-byte big-endian length followed by that many bytes (at most 65 535). The first
three frames are Noise handshake messages; every later frame is one Noise transport message whose
plaintext is a JSON document, a media chunk (below), or a part of a JSON document longer than one
frame: byte `0x02`, the part's index and the number of parts (u16 each, big-endian), then a piece.
A document's parts arrive in order, one document at a time, at most 4 MiB in all; anything else
closes the session.

## Handshake

Noise `XX_25519_ChaChaPoly_BLAKE2s`, prologue `kyokai/session/v1`. Both sides use a fresh X25519
static key per session and prove their device identity by signing it.

| Frame | Direction | Noise | Payload (JSON) |
|---|---|---|---|
| 1 | controller → host | `e` | none |
| 2 | host → controller | `e, ee, s, es` | `host_hello`: protocol, product version, source URL, device key, signature, and from 0.6.11 the host's friendly name (`name`) while its user shows it in their networks ([identity-and-access.md](identity-and-access.md), "Friendly names") |
| 3 | controller → host | `s, se` | `client_hello`: protocol, product version, device key, signature, requested permissions, two OPAQUE credential requests (or none, with the controller's description `about`, to ask without a password), a resume token when resuming, proofs with sign-in keys (see Key login), the service of a tunnel (see Tunnels), and `watch` for a status watch (see Status watchers) |

The signature is Ed25519 by the device key over `kyokai/noise-static/v1` followed by the sender's
Noise static public key. To learn whom an address reaches, the controller sends frame 1, reads
frame 2, checks its signature and closes the connection (`session.identify`; also how a
controller looks at a known host's addresses, [networking.md](networking.md), "Routes"); the host
keeps no session for it. Which route a controller takes changes nothing on the wire. The controller refuses a host whose device key does not derive the Device
ID it dialed, or that differs from the key it pinned for that ID
([identity-and-access.md](identity-and-access.md)). With a password typed it offers sign-in keys only to a host
whose key it has pinned, and takes an acceptance only when it asked without a password, the host
proved the password (its own OPAQUE finish succeeded) or the host's key was pinned already: a key
login never proves the host. Otherwise the attempt fails as `wrong-device` and the next route is
tried. Frame acknowledgements and the cursor wait to be sent as their newest value only, a pong or a
delay echo once; other urgent messages are bounded at 32 MiB, and filling that breaks the session. It holds only the permissions it asked for, whatever the verdict grants. `host_hello` carries the host's source URL,
which the controller shows (AGPL-3.0 §13).

## Post-quantum encryption

From 0.8.4 both sides add a hybrid post-quantum layer without an extra round trip, announced as
`pq-kem` and `pq-identity` (see Compatibility). Frame 2's `host_hello` carries `pq_kem`
(`{alg: "ml-kem-1024", ek}`: a fresh ML-KEM-1024 encapsulation key, FIPS 203, used for one
connection), and the host's `pq_device_key` (its ML-DSA-65 verifying key, FIPS 204) and
`pq_signature` (ML-DSA-65 over `kyokai/pq-static/v1`, the sender's Noise static key, its Ed25519
device key and the `ek`). A controller that speaks `pq-kem` answers frame 3 with an envelope
`{protocol, pq_kem: {alg, ct}, pq_sealed}`: the ML-KEM-1024 ciphertext and its `client_hello`
sealed with ChaCha20-Poly1305 under a key from HKDF-SHA256 over the KEM secret, salted with h2 and
`ct`. Its `client_hello` adds its own `pq_device_key` and `pq_signature` (over its Noise static
key, Ed25519 key and the `ct`). After the handshake every plaintext is sealed twice: first with
ChaCha20-Poly1305 under per-direction keys from the KEM secret and the final Noise handshake hash
(`kyokai/pq-transport/c2h/v1` and `…/h2c/v1`, a counter nonce), then by Noise, so a plaintext is at
most 65 503 bytes. OPAQUE's context becomes an HKDF of the handshake hash and the KEM secret. A
recorded session stays secret unless both X25519 and ML-KEM-1024 fall.

With `pq-identity` both sides check the peer's ML-DSA-65 signature next to its Ed25519 one; a
controller pins the host's ML-DSA-65 key beside its device key, and a host pins a trusted
controller's the same way. Once pinned, a peer that comes without it or with another one is refused
as a changed key (no downgrade). A peer without the tokens gets the classical handshake above, and
both sides show the session as classical; with Require post-quantum encryption on
([identity-and-access.md](identity-and-access.md), "Post-quantum policy") the controller refuses
such a host and the host such a controller (`denied`), and the session fails as `pq-required`.

## Password authentication

OPAQUE (`opaque-ke` 4: Ristretto255, TripleDH with SHA-512, Argon2id) runs inside the Noise channel
with the host's device key as the server identifier (the records exist before any controller is
known) and the Noise handshake hash as context, so a login cannot be replayed into another channel. The host has two slots, the temporary and the permanent password;
the controller sends one credential request per slot, both from the password the person typed.

| Frame | Direction | Message |
|---|---|---|
| 4 | host → controller | `challenge`: one credential response per slot; an unset slot answers with a fake record, so a controller cannot tell which slots exist |
| 5 | controller → host | `login`: the slot whose response the password opened and its credential finalization with the controller's description (`about`: name, maker, model, system), or no slot when neither opened |
| 6 | host → controller | `verdict`: accepted with the granted permissions, a resume token, the host's description (`about`) and how the controller got in (`via`: `key` with the admitting `key`, `password`, `confirmation` or `resume`; absent from 0.4.0), or refused with a reason name (`password`, `denied`, `timeout`, `busy`, `rate-limited`, `absent`: nobody can confirm, `service-down`: a tunnel's service did not answer) |

A failed `login` counts as one failure ([identity-and-access.md](identity-and-access.md)). A host that
refuses flushes its verdict and keeps the connection open until the controller closed it (at most 3
seconds): a data plane that drops unsent bytes with its socket would otherwise lose the reason. After a
correct password the host answers at once when the request is within its password grants, and
otherwise asks its user (up to 60 seconds) before the verdict. A `client_hello` without credential
requests skips frames 4 and 5: the host asks its user and sends the verdict as frame 4.

## Key login

To a host that announces `key-login`, a resume included (the host tries the token first, and the key
signs in again when the host no longer knows it, as after its engine restarted), the controller adds `keys` to its
`client_hello`: for each key it offers, `{key, signature}`, the Ed25519 public key and its
signature over `kyokai/key-login/v1` followed by h2, the host's device key and the controller's
device key (32 bytes each), both base64. h2 is the Noise handshake hash after frame 2: the host
reads it right after writing frame 2, the controller right after reading it, so a proof holds only
in its own channel and between these two devices. With keys the hello carries the controller's
description (`about`) too, since a key may admit before any login. The host looks at most at 8
proofs ([identity-and-access.md](identity-and-access.md), "Keys"): a key that admits skips frames
4 and 5, and the verdict follows at once, or after the host's user decided when more was asked
for; otherwise the password login (or the request without one) goes on as above. An authorized
key whose proof fails is refused as `password`. A controller that offered keys waits for its first
answer as long as for a confirmation.

## Resuming

A dropped connection (not a `bye`) can be resumed for 60 seconds from that drop (a session that resumed and drops again has 60 seconds anew): the controller dials again
at once, then every 3 seconds, and sends the token from the last verdict. A token is single-use, bound to the
controller's device key, post-quantum key, session kind/service (`ResumeKind`) and grant origin
(`GrantOrigin`), kept in the host's memory only and valid while its session lives and for 60 seconds
after the host saw it drop (if the OS random source fails, no token is issued). A goodbye, the host's
Disconnect, removal of the trusted device or replacement of the session voids it, even while that
session is still closing. In addition, rotating the temporary or permanent password, turning off or
removing the admitting sign-in key, disabling Connect without asking, or narrowing password grants
immediately invalidates affected automatic-grant tokens; manually confirmed sessions retain their
grant unless the trusted device is removed or the host stops serving. A valid token answers frame 3
with an accepting verdict at once (same permissions, no password, no confirmation, a new token) and
ends the session it resumes, which the host may not have noticed dropping (it would keep its capture
and encoder until its idle limit); a resume is never refused as busy, since it takes that session's
place. Anything else falls back to the login, which carries the controller's keys and the password it
was given as its first attempt did: a host whose engine restarted (as when its helper is updated)
knows no token, and the controller signs in again without anyone being asked, unless it got in by the
host user's answer. Desktop input in flight is never replayed.

To a host that announced `move`, a resuming controller adds `move: true` to its `client_hello`:
the session moves to this connection. The session is otherwise a resume like any other: its video starts again
(capture and encoder), and nothing of the old connection is handed over. Tunnels resume
differently (see Tunnels).

## Session messages

After an accepted verdict both sides exchange `{"type": …}` documents: `ping` / `pong` every
5 seconds, and also after 500 ms without a confirmed control round trip on multi-stream
connections or one second without any message on a single stream ([networking.md](networking.md),
"Switching paths"), and `bye`. A side that ends the session (closed, or its engine stopping: the engine ends
every session before it stops, waiting up to a second) sends `bye` and keeps the connection open
until the other side, which ends its session on it, closes it, or 500 ms passed: closed first,
the other side's next write would fail and it would take the connection for lost and resume it. A
session with no frame for 15 seconds is closed. Video and input follow under Media.

A desktop session hands plaintexts to its own writer. At each message boundary the writer picks
urgent messages first (including input, audio, acknowledgements and delay probes), then video,
then file contents and clipboard data. Text, images and file offers share one ordered bulk stream.
A newer copy cannot start a second multipart document in the middle of an image. Cancellation
follows its file offer. A stream's description (`video-start` and the displays message) stays
between the old and new frames in the video queue. Before starting a copy or file piece, the
sender waits for fewer than 8 video and bulk plaintexts and less than 128 KiB of queued video.
The newest local copy replaces one still waiting for room. A document already started stays
complete. Turning sharing off discards a waiting copy. An urgent message can pass
waiting chunks but has to wait for an ongoing write and bytes already in the ordered stream.

The [Android local API](architecture.md#local-api) limits a PNG submitted by the controller to
786,387 bytes. This leaves the session's 3 MiB PNG and 4 MiB document limits unchanged.

## Media

A plaintext that starts with byte `0x01` is a media chunk, not JSON: the frame number (u32), the
chunk index and count (u16 each), flags (bit 0: key frame) and the presentation time in
microseconds (u64), all big-endian, then a part of the frame. A frame is split into chunks sized
for the current bitrate (up to 65 503 bytes at high bitrates, 16 KiB at medium bitrates and 8 KiB
below 4 Mbit/s so audio and input interleave with low head-of-line blocking) and put back together
on the other side; a chunk of a newer frame drops an unfinished older one (latest frame wins),
frames over `MAX_FRAME_BYTES` (32 MiB minus 64 bytes, aligned with `localapi.MaxPacket` while still
fitting 4K raw RGBA) are dropped, and multi-stream reassembly shares a 48 MiB total ceiling. As the session starts the
controller sends `{"type": "codecs", decode, i444}`: the codecs it decodes (`h264` and `hevc`
through Media Foundation or VideoToolbox, `vp9` through Media Foundation, `vp9-sw`, `av1` and `vp8`
in software, and `mjpeg`, a NanoKVM's own pictures) and those it decodes in
full colour (`vp9-sw`, `av1`; a field older builds leave out). The host answers with
`{"type": "codec-offer", codecs}`: what it can send that the controller decodes, in its order; the
controller may choose one with `{"type": "codec", codec}`, and asks for the host's sound with
`{"type": "audio", on}` (the host sends it only to a controller granted `hear-sound`, as
plaintexts that start with byte `0x04` followed by one 10 ms Opus packet of 48 kHz stereo, none
while it is silent, the packets waiting when a frame's chunk was sent going out before its next
chunk, [remote-desktop.md](remote-desktop.md), "Sound") (`auto`, or a name of the offer; another
name changes nothing), and a resumed controller sends its viewer's `quality`, `codec`, `audio` and
`lock-after` again before its `codecs`. A controller whose viewer switches its hardware codec sends
`codecs` again (the software codecs only while it is off); the host goes on in the best of them. Before its first frame the host
sends `{"type": "video-start", codec, width, height, i444, encoder, hardware}` (`i444` and `hardware` only when true; `encoder`: `videotoolbox`, `media-foundation`, `libvpx` or `libaom`, as the encoder reports, left out for the test pattern; a `recovery` host adds `placeholder` to the test pattern's: `asleep`, `no-display`, `agent`, `no-encoder`, `retrying`, `no-codec`, `cannot-capture` or `nanokvm`; a host that announced `resolution` adds `size`, the resolution choice in force: `auto`, `native`, `2160`, `1440`, `1080` or `720`).
At each last chunk the controller queues `{"type": "received", frame}`. This acknowledges arrival
before decoding or display. Only the latest pending acknowledgement per stream is sent. It advances
the host's cumulative count only within the range sent and still outstanding. A host waits when
its window is full (3 to 48 frames per stream, [remote-desktop.md](remote-desktop.md), "Video").
A late acknowledgement alone never triggers a resend. If reassembly fails or the next frame
number skips a predecessor, the controller withholds dependent frames on that display until
a complete key frame arrives. Frame numbers wrap from `u32::MAX` to zero. The presentation
timestamp can restart with the encoder and does not determine frame order.
When `video-start` switches between single and multiplexed video, the controller retires the
old mode's queued pictures and key-frame requests. It also discards pending video on a broken
connection before resuming. The idle limit ends a dead connection.
The controller may send `{"type":
"key-frame"}` (the host then describes the stream, its displays and the codec offer again and
sends a key frame, unless the last key frame it sent is not acknowledged yet: that one is waited for, and the request neither forces another nor makes a picture due) — its GUI's requests (as it opens, after a frame it lost or failed to decode,
each second until a key frame comes), and the controller's own while its queue falls behind or leaves frames out
(at most once a second per stream, on a timer of its own, so also while no frame comes), and to a host that announced `recovery`, `{"type": "no-picture", for_ms, why}` when its viewer has shown no picture for 5 seconds (`why`: `decode-error`, `waiting` or `stale`; at most once a second; the host takes it as trouble unless its last key frame is not acknowledged yet or a picture has been due for less than 5 seconds, [remote-desktop.md](remote-desktop.md), "Video") — and,
with `control-input`, `{"type": "input", event}`; to a host that announced `input-sync` an
event may be `{"kind": "sync", held: {scans, keys, buttons}}`, the keys (by scan code and by
name) and buttons the controller holds after a stall or a resume, and the host lets go of
whatever else that session holds (at most 64 entries, all of them known, or it is dropped). While it sends video the host sends `{"type":
"test-delay"}` once a second, which the controller echoes with `reply: true`, and `{"type":
"stats", delay_ms, fps, bitrate, encode_ms, frames, sent_bitrate?, wire_bitrate?, queue_ms?}` (`encode_ms`: the last second's frames' average from
picture to frame; `frames`: how many frames it sent that second, which 0.4.0 leaves out; optional `sent_bitrate` and `wire_bitrate` report actual encoded video and encrypted wire bit/s, and `queue_ms` reports excess delivery queuing delay, omitted when 0 for compatibility); a `recovery` host adds `video`: `live`, `dark`, `recovering` or `placeholder`) ([remote-desktop.md](remote-desktop.md)); the controller may set
the quality with `{"type": "quality", preset, fps, i444, size, custom}`, where `preset` is `speed`,
`balanced`, `best` or, to a host that announced `custom-quality`, `custom` with `custom` its
percentage (10 to 2000, RustDesk's), `fps` is the viewer's cap or
less while it cannot decode that many, `i444` asks for full colour (4:4:4) where both sides do it,
and `size`, to a host that announced `resolution`, chooses the resolution (`auto`, `native`,
`2160`, `1440`, `1080` or `720`). To a host that announced `lock-after` the controller may send
`{"type": "lock-after", on}`: with `control-input`, the host locks its screen when the session
ends. With more than one display the host also sends `{"type": "displays", list, current}` (each
display's place and size, the primary first) and the controller may ask for another with
`{"type": "display", index}`. To a host that announced `dynamic-display`, a controller granted
`control-input` may send `{"type": "display-config", width, height, scale, restore,
virtual_display}` to resize or create a macOS Virtual Retina Display (`CGVirtualDisplay`) and
restore it when `restore` is true. While it sends video the host also sends `{"type": "cursor", x, y, visible}`, its pointer as
fractions of the picture, when it moves; `visible` says whether it is on the display shown. With `control-input` the host sends
`{"type": "actions", ctrl_alt_del, blocked, privacy}` as the session starts and whenever the block
or privacy mode changes, and the controller may send `{"type": "action", action}` with `lock`,
`ctrl-alt-del`, `block`, `unblock`, `privacy-on`, `privacy-off` or, to a host that announced `wake`, `wake` (an older host gets a Shift press and release from the controller's engine instead) ([remote-desktop.md](remote-desktop.md)). With `clipboard`, either side sends
`{"type": "clipboard", text}` for text copied on its side (at most 1 MiB of UTF-8, with the complete escaped JSON fitting in 4 MiB) and
`{"type": "clipboard-image", png}` for an image (base64 of an 8-bit RGBA PNG, at most 3 MiB and
3840×2160). With `files`, either side offers files it copied with `{"type": "clipboard-files", id,
files}`, each file `{path, size, dir}` (a relative path with `/` between names; at most 1000
entries and 1 GiB); the other side accepts with `{"type": "files-get", id}` and may later ask the
sender to stop with `{"type": "files-stop", id}`, and the sender gives up an accepted offer with
`{"type": "files-cancel", id}` ([remote-desktop.md](remote-desktop.md), "Files"). The contents follow
as plaintexts that start with byte `0x03` and the offer's id (u64, big-endian), then bytes: every
file of the offer in its order, each exactly its `size`; a newer offer replaces an older one. The host sends video only while the
controller may view the screen: its screen in the codec chosen from `codecs`, or the 320×180 raw RGBA test pattern (codec
`raw-rgba`) while it cannot capture, which a `recovery` host never takes for final.

## Multiple displays in one view

To a host that announced `multi-display`, a controller may send `{"type": "displays-watch",
indices}` (up to 6 host display indices, an empty list goes back to one display). The
host then sends one stream per display, each with its own encoder, frame numbers, window and
acknowledgements. Each stream is described by `video-start` with `stream` (its display index) and
its frames travel as plaintexts that start with byte `0x06` followed by the stream (u8) and the
usual media chunk header (frame u32, chunk index and count u16, flags u8, time u64). The controller
acknowledges with `received` carrying `stream`, asks for a stream's key frame with `key-frame` or
`no-picture` carrying `stream`, and gets `cursor` with `display` (which display the pointer is on;
`x` and `y` are fractions of that display). A stream that drops or waits for a key frame never holds
up the others. An input event's pointer may carry `display`: the host takes `x` and `y` as fractions
of that display rather than the one shown. A resumed controller sends `displays-watch` again before
`codecs`. Through the local API each stream's frame is packet 17 (`[17, stream, flags, time u64,
data]`, [architecture.md](architecture.md)).

## Tunnels

A session may carry a tunnel to one of the host's own services instead of the desktop
([remote-services.md](remote-services.md)). To a host that announced `tunnel` the controller names
the service in `client_hello` (`tunnel`: `ssh`, `rdp` or `vnc`) and asks for its permission alone
(`use-ssh`, `use-rdp` or `use-vnc`); a controller never sends it to a host that did not announce
`tunnel`, and stops after frame 2 instead (`unsupported`). The host admits it like any permission,
then connects to its service on its loopback (127.0.0.1, then ::1) and sends the accepting verdict
only once that connection is open; when the service does not answer within 3 seconds it refuses
with `service-down`. After the verdict the bytes travel as plaintexts that start with byte `0x05`,
each followed by up to one frame's worth of the stream, in order, both ways. Besides `ping`,
`pong` and `bye`, resumable tunnels use `got` and VNC can carry local UDP media (`0x07`,
[remote-services.md](remote-services.md)). A side whose service or client ends
sends `bye` after the bytes it read, and the other side ends too. A tunnel with no frame from its
peer for 60 seconds is closed.

A tunnel's verdict carries a resume token only to a controller that announced `move`; to any
other the tunnel ends with its connection, as before. A resumable tunnel counts its bytes both
ways. Each side retains unconfirmed stream bytes and stops reading new pieces from its service
or GUI once it holds 16 MiB. It confirms the total received with
`{"type": "got", n}` every 512 KiB or 250 ms, and at least once a second, so the peer always
hears it. On each connection both sides send `got` first, and the bytes the other missed go again
before anything new; a part is kept before it is written, so one a failed write took goes again.
The controller, having heard nothing for 3 seconds (time spent handing the host's bytes to a
slow GUI aside; the watch runs beside its writes), lets the connection go and resumes the tunnel with its token. The host's tunnel keeps its service
connection open meanwhile and waits up to 60 seconds for the resumed connection, which it takes
over; the session the resume opened ends unseen, and the next token stays bound to the tunnel's
own session.

## NanoKVM sessions

A session may carry the computer wired to the host's NanoKVM USB instead of the host's desktop
([remote-services.md](remote-services.md), "NanoKVM USB"). To a host that announced `nanokvm` the
controller sets `nanokvm: true` in `client_hello` and asks for `use-nanokvm` alone; it never sends
it to a host that did not announce `nanokvm`, and stops after frame 2 instead (`unsupported`). The
host refuses it as `service-down` when it does not offer its NanoKVM (before anyone is asked) or
its serial port does not open, and as `busy` while another is connected; otherwise it admits it
like any permission, with no resume token. The session then runs as a desktop's — the video with
`codecs`, `codec-offer` and acknowledgements, input events, `actions` — on the wired computer:
the codec offer adds `mjpeg` (each frame one JPEG, a key frame) when the host can send the card's
own pictures and the controller decodes them, the host offers the actions `ctrl-alt-del` and
`wake` (a Shift press), and there is no sound, clipboard, files, display list or pointer.

## Status watchers

A session may watch the host's status instead of carrying the desktop
([remote-desktop.md](remote-desktop.md), "Host status"). To a host that announced `status` the
controller sends `watch: true` in `client_hello` and asks for `see-status` alone; it never sends it
to a host that did not announce `status`, and stops after frame 2 instead (`unsupported`). The host
admits a watcher only with a correct password or a key within its password grants while Connect
without asking is on, and never asks its user: anything else is refused as `denied`. A watcher's
verdict carries no resume token. After it the host sends `{"type": "system", at, uptime_s, cpu,
memory, gpu, disk, disk_io, net, battery, services, offers}` with each sample, every 2 seconds, besides `ping`,
`pong` and `bye`; there is no video, input or other message. The watcher says the pace it wants
with `{"type": "pace", "slow": bool}` as the watch starts and whenever it changes, and the host
samples every 5 seconds while every watcher asked for `slow`; hosts before 0.6.3 ignore it, as
every host that announced `status` ignores message types it does not know, and keep to 2 seconds.
The host ends the watch with `bye` when `see-status` leaves its password grants, and either side
closes one with no frame for 15 seconds.

## Compatibility

The wire stays protocol 10; abilities added since 0.4.0 are announced, never assumed. `host_hello`
and `client_hello` carry `features`, a list of tokens; a build that sends the list (even empty)
ignores message types, permission names and session actions it does not know (including legacy
`ai-*` wire messages from older 1.x peers, while a non-empty `want` whose permissions are all
unknown is refused as `denied` and empty `want: []` login-only sessions remain admitted), while
0.4.0 and older send none and end a session on them. So a newer build sends a new message type, a
new permission (in `want` or `granted`) or a new refusal only to a peer that announced the token it
belongs to, and a missing list means the 0.4.0 set. Both hellos are otherwise unchanged, and 0.4.0
ignores fields it does not know, so the two talk with what both have. `host_hello`'s `name` (0.6.11) needs
no token: a build that does not know it ignores it. A peer whose protocol lies
outside the range this build speaks (10 to 10) is refused as incompatible.

| Token | Brings |
|---|---|
| `key-login` | sign-in with an SSH-style key ([identity-and-access.md](identity-and-access.md)) |
| `tunnel` | tunnels to the host's own SSH, Remote Desktop and VNC; permissions `use-ssh`, `use-rdp`, `use-vnc` |
| `status` | quiet status watchers and the `system` message; permission `see-status` |
| `input-sync` | the controller's `sync` input event (the keys and buttons it holds) |
| `wake` | the `wake` session action (the host wakes its displays) |
| `recovery` | the controller's `no-picture`; the host's `placeholder` in `video-start` and `video` in its stats |
| `nanokvm` | sessions of the computer wired to the host's NanoKVM USB (`client_hello`'s `nanokvm`); permission `use-nanokvm` |
| `resolution` | the controller's resolution choice (`quality`'s `size`); the host's `size` in `video-start` |
| `custom-quality` | `quality`'s `custom` preset and percentage |
| `lock-after` | `lock-after`: the host locks its screen when the session ends (Windows hosts) |
| `move` | a resume that moves the session (`client_hello`'s `move`); resumable tunnels and `got`; healthy sessions moving to a better route ([networking.md](networking.md), "Switching paths") |
| `pq-kem` | the hybrid X25519 + ML-KEM-1024 handshake and transport (`host_hello`'s `pq_kem`, frame 3's envelope; see Post-quantum encryption) |
| `pq-identity` | ML-DSA-65 device signatures (`pq_device_key`, `pq_signature`) and their pinning |
| `multi-display` | `displays-watch`, streams tagged `0x06`, `stream` and `display` on stream messages, a pointer's `display` |
| `quic-v1` | multi-stream QUIC transport (Control, Video and Bulk streams + RFC 9221 unreliable datagrams for audio, cursor and unbiased RTT probes) with per-channel HKDF keys derived from the Noise+PQ verdict's `media_key` |
| `kcp-v1` | pure-Rust KCP-Turbo ARQ transport with independent Control/Video/Bulk streams and unreliable datagrams sharing UDP port 47310 |
| `compact-ctrl` | compact binary control frames (`0x08` RTT probe/echo, `0x09` cursor, `0x0A` frame acknowledgement) |

## Decoders

Every frame is size-checked before it is read, decrypted before it is parsed, and parsed into
fixed types; a message type or a name this build does not know is ignored (see Compatibility),
anything else malformed closes the session. The protocol is versioned: a peer outside the range
this build speaks is refused with a reason.
Randomized tests feed both ends garbage, wrongly framed and truncated input, also after a real
first handshake message, and damaged identity backups: every connection ends, nothing panics, and a
damaged backup never changes the identity.
