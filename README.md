# gpb — Google Photos backup

A small always-on appliance that copies a Google Photos library to a disk you own, and gives
you a web page to decide what it copies. It drives a real signed-in browser session rather
than the Library API, whose read scopes Google removed on 31 March 2025.

![The overview page: what is backed up, what is running, and whether the Google session is still good](docs/overview.png)

The design and the reasoning behind it live in [DESIGN.md](DESIGN.md). This file is the short
tour.

## What it does

- **Backs up on a schedule**, once a day, resuming a run that was cut off rather than starting
  the day again. Files land in a pool laid out by capture date, with EXIF and GPS untouched and
  videos untranscoded, and `<photos>/albums/` is a symlink view so the backup is browsable in a
  file manager.
- **Curation is the point.** Follow an album in full, follow only items you pick, or leave it
  alone. Whole-library backup is one switch, with an optional "taken since" date, and can look
  only for what is new each night while still walking all of it once a week.
- **Shows you the photographs while you choose**, including the ones it has deliberately not
  downloaded: thumbnails are fetched through the daemon and cached, because the browser has no
  Google session and must never be given one.
- **Finds a photograph by what is in it, and by who is in it**, with two services you run beside
  it. [Both are off](#search-by-description-and-people) until you give gpb their addresses.
- **Says what it is doing** — a live progress block per album and per file while a run works,
  a history of past runs with counts, bytes and outcomes, and a review queue for items that
  appeared in a picked album after you curated it.
- **Survives Google's session expiry** by warming the session on a schedule and, when that is
  no longer enough, letting you sign in through an embedded browser from your phone without
  touching the server.
- **Reports to Home Assistant** over MQTT, building its own entities through MQTT Discovery.
- **Holds an encrypted vault** behind a passphrase of its own, for photographs and files that
  should not lie on the disk in the clear. Files can be sealed into it while it is locked.
- **Keeps local albums** that Google never sees: upload to them from the browser or the phone, and
  find them in `albums/` beside the rest. Any album downloads as one zip file.
- **Comes with an [Android app](#the-android-app)**, and with pages that work on a phone without it.

## Choosing what to back up

Every album the account can see, with what has been backed up out of each, and one selector per
row. Followed albums sort to the top until you click a heading; the 49 nameless bundles of shared photos are collapsed
into a section of their own; a picked album with nothing picked earns a badge, because that is
the one state that looks followed and backs up nothing.

![The album list](docs/albums.png)

Nothing here needs Google to be reachable. The list, the counts and the thumbnails all come out
of the local database, and each album has a "Refresh from Google" of its own for when you want
it to be current.

## Picking individual photos

![An album's grid, with per-item state and sizes](docs/album.png)

Click to pick, shift-click for a range, or select the whole album server-side without the
browser ever handling every key. Selections live in the database, so scrolling a
ten-thousand-item album never loses them. Each cell says what state its item is in: backed up,
failed, waiting for a decision, gone from Google, or a video.

## Finding a photo

![The photo page: the whole library as one grid, with the years down the right edge](docs/photos.png)

The Photos page is everything the account holds, newest first, as one grid — fifty thousand
items on the library this was built against — and every album is laid out the same way. The
months are headed, the month you are in floats at the top, and the years run down the right
edge: drag along them and the page lands on any month in a few years' worth of photographs.
Only the rows near the window are ever in the page, and the pictures are fetched once it stops
moving, because each thumbnail is one request to Google and a drag across a decade passes
thousands of them. Click a photo to look at it full size, from the file on disk; the arrow keys
step through the whole library from there.

**All**, **Photos** and **Videos** above the grid keep one kind and leave out the other, on the web
page and in the Android app, together with whatever place is being searched for.

Type a place into the box above the grid — a town, an island, a country — and the grid is
narrowed to the photos taken there. Where a photo was taken is read once out of the backed-up
file itself, from the GPS tag a phone writes, so this works for everything on disk and needs
nothing from Google; about six in ten of the JPEGs in the library this was built against carry
one, and nearly every HEIC. The name is turned into an area by one query to OpenStreetMap, the
one server besides Google that gpb talks to without being given its address, and the name is all
it is sent. Set `lookup_url` under `[places]` to a Nominatim of your own, or to nothing to have no
search by place at all.

## Search by description, and People

Each of these, and the descriptions further down, needs a service of its own beside gpb. Each is off
until gpb is given an address, under Settings → *Photo search, faces and descriptions* or in
`config.toml`, and each works without the others.
The deploy guides say how to run them, under
[Quadlet](deploy/quadlet.md#9-search-by-description-and-faces-optionally) and under
[Compose](deploy/compose.md#7-search-by-description-and-faces-optionally).

**Search by description.** With a search service the Photos page has a **What** box beside
**Where**. Type what is in the picture, "a dog on a beach", in any language the model knows, and
the grid shows the 200 items closest to it, best first rather than by date. It combines with a
place, with Photos or Videos, and with a person. It is a ranking and not a filter: there is no
cut-off, so words that nothing in the library matches still bring back the nearest there is. Any
server will do that speaks the OpenAI embeddings API, takes a picture as input and answers with
768 numbers; `embeddinggemma-2` is what gpb was measured with.

**People.** With a face service gpb groups the faces it finds, and the People page shows one cover
for each person. A person is made once the same face turns up in three different pictures. You can
give them a name, hide the ones you do not care about, merge two that are one (gpb asks "Are these
the same person?" where it is not sure), and take photos away from somebody they were wrongly given
to. The grouping is a guess and it will get some wrong. **Delete all face data** in Settings erases
every face, person and name at once. While you look at one photo, **Info** lists the people in it,
each leading to their photos.

**Descriptions.** With a chat server that speaks the OpenAI chat completions API and has a model
that can see pictures, gpb writes two or three sentences about each backed-up photo, and **Info**
shows them, on the web and in the app. A machine writes them and they can be wrong. They are not
what **What** searches: that looks at the pictures themselves and never reads them. gpb writes from
23:00 to 07:00 unless you say otherwise, in English unless you name another language. Every request
to such a server keeps its graphics cards awake and can push a model out of them, so where the
server's `/health` says which models are loaded, gpb looks there before each request and never asks
for one that is not loaded while the server is awake, and a server that sleeps is woken only if you
let it. **Delete all descriptions** in Settings erases them, and while the address is set they are
written again.

gpb works through the backup in the background, newest first, and the pages say how far it has got;
the first pass over a large library takes many hours. Only what is on disk is looked at. For what it
cannot decode itself, a HEIC or a video, it asks Google for a picture, at most one a second and
never while a backup runs; a video is looked at as that one still.

**What is sent where.** A reduced copy of each backed-up picture goes to the addresses you give and
nowhere else, and what you type into What goes to the search service. Names and everything the
services say stay in gpb's own database on your disk, and none of it goes to Google. Nothing in the
vault is looked at, and moving a photo there erases what was stored about it, including a person who
had no other photo. The face service asks for no password, so put it on a network only gpb is on,
and its usual models are licensed for non-commercial use only. gpb ships none of these services and
no model.

## Watching it work

![The activity page: the run in flight above, the history below](docs/runs.png)

The live block is the run happening now — what it has listed, what it has downloaded, and the
file each worker is partway through. Below it is every run that came before, including the ones
that went badly: an interrupted run and a partial one say so, and a partial one says what was
still failing when it ran out of work it could do.

## Encrypted vault

Sensitive photographs, videos and arbitrary files (such as items you keep in Google Photos'
Locked Folder) can live in a passphrase-encrypted vault under `<photos>/vault/`, completely
separate from the plaintext pool, `state.db`, `/photos/albums/`, the disk thumbnail cache and
Home Assistant MQTT.

- **Post-quantum hybrid encryption.** Each item is sealed in a single pass with Go 1.26's
  `crypto/hpke` `MLKEM1024-P384` hybrid KEM (NIST FIPS 203 Category 5 + P-384) and chunked
  64 KiB `XChaCha20-Poly1305`, with the private seed wrapped by Argon2id (128 MiB) under a
  passphrase separate from the web UI password, plus a one-time 56-character Crockford Base32
  offline recovery key. Changing the passphrase re-wraps only the keyslot.
- **Seal while locked.** Uploads via `/vault` or `gpb vault add` encrypt directly to the
  public key into an inbox and remain unreadable — even to the running daemon — until you
  unlock. Opening the vault absorbs the inbox into a symmetrically authenticated encrypted
  index (`index.gpbv`) and streams videos with O(1) HTTP Range seeking straight from encrypted
  chunks, without ever writing decrypted bytes or thumbnails to disk.
- **Move from your library.** Any backed-up photo can be copied or moved into the vault from
  the photo viewer or `gpb vault move`. Moving verifies the sealed hash, removes the local
  plaintext copies and cached thumbnails, scrubs the database WAL, and records fail-closed
  HMAC exclusions in `/data/vault/` so future nightly syncs will not silently re-download it.
  `gpb` never deletes from Google Photos, so moving removes only the local plaintext copy —
  delete the original in Google Photos (and empty Google's bin) if you want it gone upstream.
- **Transport and locking.** Web unlock and uploads require HTTPS (or direct non-container
  loopback) so the vault passphrase never crosses a LAN in the clear. Unlocked keys stay in
  RAM per web session, auto-lock after 15 minutes of inactivity (configurable in Settings),
  and are wiped on logout, restart or daemon exit. Failed attempts persist on disk so a
  container restart cannot bypass lockout.

## The Android app

Every [release](https://github.com/sodre90/gpb/releases/latest) from 0.6.0 on carries the app as
`gpb-<version>.apk`. Download it on the phone, open it, and let Android install an app from your
browser when it asks. It is not in the Play Store, so it does not update itself: install the next
release's file over it. It needs Android 8 or later. It searches by description and has People
too, when the server has them.

Sign in with the address you use for the web pages and the same password. If gpb made its own
certificate, the app shows that certificate's fingerprint before it sends the password. Compare it
with what the server says, once, and the app refuses any other certificate from then on:

```bash
openssl x509 -in <data>/tls/self-signed.pem -noout -fingerprint -sha256
```

[android/README.md](android/README.md) has what it stores, what it does not, and how to build it.

## Settings, and Home Assistant

![The settings page, with the broker's connection state under the Home Assistant fields](docs/settings.png)

Name a broker and the daemon publishes what the backup is doing using Home Assistant's own MQTT
Discovery, so nothing has to be written in YAML at the other end: twelve sensors, three buttons
(back up now, refresh albums, check the Google session) and a library selector arrive as one
device. A button pressed on a dashboard goes through the same runner as the button on the page,
and is refused by the same
one-run-at-a-time rule.

The broker is dialled again the moment you save, and the connection line above says how that
went — including what the broker said when it refused, which is almost always a credential the
broker does not know rather than a network it cannot reach. "Try again" re-dials without changing
anything, for the broker that was simply down.

The page can also be served over https, which matters more here than on most home appliances: the
password it takes unlocks a Chrome profile that is a whole Google account rather than a
Photos-scoped token, and the cookie it hands back is as good as the password. Off by default, so
an install that upgrades into it answers where it always did. Chosen, gpb writes itself a
certificate for the address in that same box — there is no certificate authority on a home network
and no domain name to be issued one for, so the browser warns once and you accept it, which
encrypts the wire and proves nothing about who is at the far end. A certificate from somewhere
else can be pointed at instead; either way it is tried when you save rather than at the next
start, because a daemon that will not listen is a daemon whose settings page cannot be reached to
correct it.

Encryption, like the schedule and the limits, is read once when the daemon starts, so the page ends
with a Restart button — which is also the only way to reach a setting whose whole effect is that
the page moves to another address. It stops the daemon and leaves starting it again to whatever
runs it, so it appears only in a container, where something does.

## Running it

Two guides. You want one of them, not both.

**[Docker Compose](deploy/compose.md)** — pull and up:

```bash
curl -O https://raw.githubusercontent.com/sodre90/gpb/main/docker-compose.yml
mkdir -p data photos && chmod 700 data && sudo chown 1000:1000 data photos
docker compose up -d
docker compose exec gpb gpb passwd    # then open http://localhost:8090/
```

**[Rootless Podman + systemd Quadlet](deploy/quadlet.md)** — what this actually runs on: systemd
owns the lifecycle, the pool stays owned by your login user, and it comes back after a reboot.

The image is [`sodre90/gpb`](https://hub.docker.com/r/sodre90/gpb), linux/amd64, and it carries no
Google Chrome: the container fetches Chrome from Google into its own data volume the first time it
starts, which is why that volume wants about a gigabyte free and why the first start takes a minute
longer than the rest. The Licence section says why it is done that way. Locally, without a
container at all:

```bash
export GPB_DATA_DIR=./data
go run ./cmd/gpb passwd     # set the web password
go run ./cmd/gpb daemon     # serves http://localhost:8080
```

There is a command line too, which does everything the daemon's own scheduler does:

```
gpb daemon                 run the web UI and the session keepalive loop
gpb status [--healthcheck] report the Google session state of a running daemon
gpb passwd                 set the web UI password
gpb version                print the release this binary was built from

gpb albums [--local]       list the albums, refreshing from Google unless --local
gpb follow <id> [--mode all|picked]
                           back up an album; ids may be shortened to any unique prefix
gpb unfollow <id>          stop backing up an album
gpb sync [--limit N]       run one backup pass now
gpb links                  rebuild <photos>/albums/, the symlink view of the pool
gpb verify [--repair]      re-read the backed-up files and check them against their hashes
gpb duplicates [--delete] [--link]
                           list photos kept as more than one file
gpb probe <key|file>...    ask Google for items as a run would and say what came back
gpb vault <subcommand>     manage the post-quantum encrypted vault (init, status, add, move,
                           list, export, verify [--deep], passwd, recover, rotate-recovery,
                           quarantine, unexclude, rm)
```

`verify` is the one nothing else does: a run notices a file that has *gone*, but a file quietly
rotted by a failing disk keeps its name, its size and its place in the pool, and only re-reading
it says so. The daemon runs it once a month on its own and fires the notify hook as
`verify_problems` when it finds damage; run by hand, it exits non-zero when it found anything, so
a script needs no output parsing to notice. `--repair` puts the damaged files back on the work
list for the next run to fetch again, and deletes nothing.

`probe` is for questions a backup cannot answer about itself — whether a motion photo arrives with
its video, what an edited photo downloads as. It asks Google for the items you name, by media key
or by their file name in the pool, exactly as a run would, and says what came back: the host, the
type and size, what the bytes actually are, and whether they match the file on disk. It writes
nothing to the pool or the database, and never prints the signed address it fetched from.

`duplicates` is the one thing that does delete (the Review page offers the same list, with one
button that does what `--delete` does), and only one kind of file. Google's listing
sometimes carries a photo under a second key for a while and then drops it; the second copy was
backed up while it was there, and is written off when it goes. When the photo is still backed up
under the key that stayed — the same bytes, or the same name taken in the same second and at
least as large — the written-off copy is nothing but disk. `gpb duplicates` lists those pairs and
touches nothing; `--delete` removes each written-off file and its row, after re-reading the copy
that stays and checking it still hashes to what was recorded. A kept copy that cannot be read, or
reads as something else, keeps its twin: the twin may be the only good copy left.

The other way a photo ends up on the disk twice is not a mistake of Google's listing but a habit
of its naming: the same photograph has one key in an album and another on the library timeline,
so following both used to fetch it twice — 626 GB of the pool this was built against. A download
that hashes to bytes already held now becomes a second name for that file, a hardlink, and every
backup ends by linking the copies still kept as separate files — both are re-read and checked
against their hashes first. The first backup after upgrading converts everything an older release
made, which on a large library is hours of reading; the Review page counts what is left and has a
button to do it now, and so does `gpb duplicates --link`. Whatever copies the pool elsewhere
should keep hardlinks (`rsync -H`), or the copy stores those photos twice.

Browser login works on macOS too, with one difference: instead of the embedded noVNC canvas,
Chrome opens on your own screen and the web UI tells you to sign in there and come back. The VNC
chain is skipped because macOS Chrome is a Cocoa app that cannot render into an X display at all.
Chrome is found automatically under `/Applications`; point `GPB_CHROME_PATH` at it if you keep it
elsewhere.

Requires Go 1.26.12 or later.

## Configuration

One file, `$GPB_DATA_DIR/config.toml`, written with defaults on first run. Everything has a
default except the web password, so a fresh install needs `gpb passwd` and nothing else. The
backup time, the broker settings and the password are re-read from the file as they are used, so
editing those on the settings page takes effect straight away; the keepalive interval, the warmup retries and
browser timeouts, the limits, the thumbnail cache and the notify hook are read when the daemon starts. `GPB_DATA_DIR`, `GPB_PHOTOS_DIR`,
`GPB_CHROME_PATH`, `GPB_NOVNC_DIR` and `TZ` are the only environment overrides. One further variable is
read but is hardly yours to set: `container`, which Podman sets itself and the compose file sets for
Docker, and which is how the settings page knows a Restart would be followed by a start.

The services of [search, People and descriptions](#search-by-description-and-people) are read when
the daemon starts too:

```toml
[search]
url     = ""                  # e.g. "http://gpb-search:8000"; empty = off
model   = "embeddinggemma-2"
api_key = ""                  # only for a server that asks for one

[faces]
url   = ""                    # e.g. "http://gpb-faces:3003"; empty = off
model = "buffalo_l"

[descriptions]
url      = ""                 # e.g. "http://gpb-descriptions:8000"; empty = off
model    = "mistral-5-nano"
api_key  = ""                 # only for a server that asks for one
language = "English"
from     = "23:00"            # local time; from and until both empty = at any time
until    = "07:00"
wake     = true               # may wake a server that sleeps
```

See [DESIGN.md §12](DESIGN.md) for the annotated file.

## Three things worth knowing before you run it

- **The profile directory is a full Google account credential**, not a Photos-scoped token.
  Anyone who can read `$GPB_DATA_DIR/profile` can read the account's Gmail. Mode 0700 and a
  non-root container are the actual boundary; see DESIGN.md §15.
- **Encryption is off by default**, so until you turn it on the password and the session cookie
  cross the LAN in the clear — and that cookie opens an interactive, fully authenticated Google
  browser. Off is the right default for an appliance that has to answer somewhere before it can
  be configured at all, and the wrong setting to leave alone if anything on the network is not
  yours. Settings → Encryption, then Restart.
- **Google does not offer this.** There has been no supported way to read your own library since
  the Library API's read scopes went, so gpb drives the same private endpoints the Photos website
  drives, with a session you signed into yourself. They are undocumented and can change without
  notice: a run that breaks after such a change is the expected failure mode rather than a
  surprise. Whether an account is ever challenged for looking automated is Google's call, and
  nothing here can promise otherwise. Your library, your hardware — and your account risk.

## Layout

```
cmd/gpb/                 daemon | status | passwd | albums | follow | unfollow | sync | links | verify
internal/auth/           chromedp warmup, session export, headful re-auth stack
internal/config/         config.toml: defaults, validation, the password hash
internal/gphotos/        the batchexecute protocol: listings, downloads, thumbnails
internal/store/          SQLite: albums, items, selections, runs
internal/syncer/         the backup run itself — listing, download, resume, retry
internal/engine/         assembling a run: warm the profile, harvest the session, wire the syncer
internal/links/          <photos>/albums/, the symlink view of the pool
internal/thumbs/         thumbnail fetch and disk cache
internal/pictures/       a backed-up item as an upright picture, for search, faces and descriptions
internal/recognition/    search, faces and descriptions: the services, the sweep, the grouping
internal/vault/          post-quantum encrypted vault (HPKE MLKEM1024-P384, Argon2id, AEAD)
internal/web/            every page, its templates and its stylesheet
internal/homeassistant/  the MQTT bridge and its discovery messages
internal/daemon/         scheduler, keepalive, notify hook, wiring
android/                 native Kotlin + Jetpack Compose Material 3 Android app (dev.gpb.app)
deploy/                  the two installation guides, the Quadlet unit, the image's entrypoint
design/                  the web design brief, and static previews of every page
docs/                    the screenshots this README shows
spike/                   Phase 0 throwaway protocol spike (separate Go module)
```

## Tests, and these pictures

```bash
go test ./...              # main module
cd spike && go test ./...  # spike module
```

The screenshots above are the real pages — the same handlers, templates and stylesheet the
daemon serves — photographed against an invented library: made-up album titles, made-up
filenames, and thumbnails painted in the test rather than photographed anywhere. Nobody's albums
or photographs belong in a repository, and inventing the library rather than blurring a real one
leaves nothing to redact. To redraw them:

```bash
GPB_SCREENSHOTS=1 go test ./internal/web/ -run Screenshots
```

A couple of tests drive a browser rather than reading markup, because whether a photograph fits
the window, or whether starring an album reloaded the page under the reader, are questions no
rendered HTML answers. They are skipped by default, for the same reason as the pictures — they
want a Chrome:

```bash
GPB_BROWSER=1 go test ./internal/web/ -run 'Viewer|AlbumsPage|Timeline|Mobile|People'
```

## Where it has got to

Backing up, curation, the review queue, the run history, the settings page, the scheduler,
notifications and the Home Assistant bridge are all built and running against a real library of
around 96,000 items across 181 albums. The two gaps 0.1.0 shipped with are closed: `gpb verify`
re-reads what is on disk, and the daemon takes a weekly copy of its database beside it.

## Licence

[Apache-2.0](LICENSE), copyright 2026 perdos.

Not affiliated with, endorsed by or sponsored by Google LLC. "Google Photos" and "Google Chrome"
name the things this talks to, and nothing more.

The published image contains no part of Google Chrome, which is not free software and is not ours
to hand on. The container downloads it from Google's own server into its data volume the first
time it starts, so what is redistributed here is this project, and Chrome reaches you from Google
under the terms you accept there — as it would installing it on a laptop. Chromium would avoid the
question entirely and does not work: the reason, measured, is in
[deploy/README.md](deploy/README.md).
