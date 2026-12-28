# Google Photos Backup — Design Document

Status: built, running, and released as **0.1.0** on 2026-08-13 under **Apache-2.0**, against a
real library of ~96,000 items across 181 albums. The binary is `gpb` and the name is settled.

This stays a design document rather than becoming a manual: it is the reasoning, including the
parts of it that turned out to be wrong, and sections carry their own *Built* notes recording
what building found. README.md is the tour; installation is `deploy/compose.md` or
`deploy/quadlet.md`, whichever way in you take.

One consequence of the release runs through the whole document: it is written for one box on one
LAN, and other people now read it. Where a decision was measured on that box the measurement
stays — it is the evidence — but the box's own address, paths and ports have moved out of
`deploy/` and into the reader's hands.

## 1. Problem statement

Google Photos holds the canonical copy of the user's photo library. There is no longer any
sanctioned way to continuously back it up:

- **Library API — dead for this purpose.** On 31 March 2025 Google removed the
  `photoslibrary.readonly`, `photoslibrary`, and `photoslibrary.sharing` OAuth scopes. The
  surviving scopes (`appendonly`, `readonly.appcreateddata`, `edit.appcreateddata`) only see
  media the calling app itself uploaded. An app can no longer read the user's existing
  library or albums at all. `gphotos-sync` was archived by its maintainer for exactly this
  reason. Even before the scope removal the API was not a true backup: it transcoded video
  and stripped GPS EXIF from downloads.
- **Picker API — interactive only.** Requires a per-session human selection in a Google UI;
  cannot drive unattended periodic sync.
- **Takeout — rejected.** Whole-library only, roughly two-month minimum practical cadence,
  multi-hundred-GB archives to download and unpack each time, and metadata scattered into
  sidecar JSON that must be re-merged. Unfit for incremental, curated backup.

What remains is the Google Photos **web application**, which a logged-in browser can use
freely and whose Download action yields the true original bytes (full EXIF including GPS,
untranscoded video). This project scrapes that surface — deliberately, with eyes open.

### Risks, stated plainly

- **Undocumented internal endpoints.** The web app speaks Google's private `batchexecute`
  RPC protocol. Google can and does change RPC ids, payload shapes, and page structure
  without notice. Every such change is a breakage we must detect and fix by hand. This
  project has a permanent maintenance tail; it is not write-once software.
- **ToS grey area.** Automating one's own account through the web UI is contrary to a
  literal reading of Google's ToS. Worst realistic case is account-level friction:
  captchas, forced re-login, or (unlikely at polite request rates against one's own data)
  account action. The design throttles hard and mimics a normal browser to stay boring.
- **Bot detection at login.** Google sometimes refuses logins from automated or unusual
  browsers ("This browser or app may not be secure"). Mitigations in §6; residual risk
  remains.

The user has accepted these trade-offs; the design's job is to contain them (single
volatile protocol package, drift detection, loud failure, easy re-auth), not to eliminate
them.

**Since 0.1.0 that paragraph has a second audience.** Whoever runs this takes the same risks on
their own account, so the README states them rather than leaving them to be discovered: the
endpoints are undocumented and change without notice, a run that breaks after such a change is
the expected failure mode, and whether an account is ever challenged for looking automated is
Google's call. None of it touches the licensing — the ToS is a contract between an account holder
and Google, not a claim on this code, and nothing here circumvents authentication: the user signs
in themselves, in a real browser, to their own account. The one genuine distribution constraint
is Google Chrome (§13), which is why the published image contains none of it and fetches it from
Google on the first start.

### Prior art

- `perkeep/gphotos-cdp` and the maintained `spraot/gphotos-cdp` fork (Apache-2.0, active
  May 2026): drive Chrome via CDP end-to-end. Persistent Chrome profile dir for auth
  (`chromedp.UserDataDir`), `--disable-blink-features=AutomationControlled`, navigation via
  `photos.google.com/photo/{id}` and `/album/{id}` URLs plus arrow-key traversal, downloads
  by triggering the UI Download action with `browser.SetDownloadBehavior` routing files to a
  directory, download completion tracked via `EventDownloadWillBegin`/`EventDownloadProgress`.
  Logout detected via `signin/rejected` URL and login timeout. Proves the auth model and the
  originals-quality claim, but doing *everything* through the browser is slow and fragile —
  hence our hybrid.
- `xob0t/Google-Photos-Toolkit` (userscript): drives the internal `batchexecute` API
  directly from a logged-in browser — enumerating the library by upload/taken date, listing
  albums and album contents, item metadata, trash operations. Proves that **listing over
  plain HTTP with session cookies is feasible** and documents much of the protocol. This is
  the main reference for our protocol module.

## 2. Fixed requirements (already decided)

1. Hybrid access: real browser (CDP) only to establish/refresh the session; plain Go HTTP
   client for listing and downloading.
2. Go.
3. Interactive curation via a **web UI** served by the daemon itself: select albums and
   individual items to sync from any browser on the LAN. (This replaces the earlier
   Norton Commander-style TUI requirement, which is dropped, not deferred.)
4. Deployment target: an always-on **Fedora server on the home LAN, x86_64**, running the
   app as a container under **rootless Podman with a systemd Quadlet unit**, on a schedule.
   Downloaded photos live on **local disk** on that box. Everything measured below was measured
   on that machine; since the release it is one deployment rather than the only one, and Docker
   Compose is supported beside the Quadlet (§13).
5. The Google account authenticates with **password + Android phone-prompt approval**.
   Standard login therefore works in a containerised Chrome (no platform authenticator
   needed) — this closes the earlier open question about passkey-only accounts.
6. Web UI protection: a **single configured password plus an HTTP-only session cookie**,
   reachable on the LAN only. Auth is the app's own job — not "none", not delegated to a
   reverse proxy.

## 3. Architecture overview

One Go binary, several subcommands, one container, one long-lived process:

```
gpb daemon   container entrypoint: web UI server + scheduler + keepalive
gpb sync     one headless sync run (the scheduler invokes the same code in-process)
gpb albums   list albums, refreshing from Google unless --local
gpb follow   set an album's sync mode (all | picked); gpb unfollow clears it
gpb links    rebuild the album symlink view (§8) from the store, without touching Google
gpb status   session health, last runs, pending counts; --healthcheck for the container
gpb verify   re-hash downloaded files against the store; --repair queues the bad ones again
gpb duplicates  list written-off files that are copies of photos still backed up; --delete removes them
gpb passwd   set/replace the web UI password (writes an argon2id hash into config)
gpb version  the release this binary was built from
```

*All built.* `version` was not in the original list and became worth a
subcommand the moment other people could build this: the number is a constant in the source, not
a linker flag, because the image is built by hand on the box it runs on and a flag left off one
midnight build is a binary that cannot say what it is. It also heads every start in the journal.

`albums`/`follow`/`unfollow` are the CLI half of album selection; the web picker (§10) is
the other half over the same `albums.sync_mode` column. Album ids are ~50 characters, so
every command that takes one accepts any unambiguous prefix and refuses an ambiguous one.
`sync --limit N` caps items per run, which is what makes a first run against a large
library safe to try.

```
                  ┌──────────────── container (rootless podman, Quadlet) ────────────────┐
                  │                                                                      │
 browser on LAN ─▶│  web UI :8080 ── login, albums, item grid, review queue, runs,       │
 (desktop/phone)  │      │           settings, re-auth page (noVNC, on demand, proxied)  │
                  │      │ in-process                                                    │
                  │      ▼                                                               │
                  │  scheduler/keepalive ─▶ sync: warmup (headless Chrome) ──┐         │
                  │      │                                                     ▼         │
                  │      ▼                                          /data/profile        │
                  │  /data/state.db ◀── store                     (Chrome user dir)    │
                  │      ▲                                                               │
                  │      │        gphotos HTTP client ─▶ list albums/items,              │
                  │      │                  │            thumbnails, download originals  │
                  │      └──────────────────┤                                            │
                  │                         ▼                                            │
                  │  /photos/… (originals, atomic writes)   /data/cache/thumbs           │
                  │                                         (disposable, LRU-capped)     │
                  └──────────────────────────────────────────────────────────────────────┘
```

Component boundaries:

- **`auth`** — owns the Chrome profile. Launches the browser (headful for the re-auth
  flow, headless for warmup), asserts logged-in state, exports cookies + page tokens to a
  `Session` value consumed by the HTTP client. The *only* package that touches chromedp.
- **`gphotos`** — the volatile protocol package. Speaks batchexecute over `net/http` using
  a `Session`: list albums, page through album/library contents, resolve original-download
  URLs, fetch bytes, fetch grid thumbnails. All knowledge of Google's wire format is
  confined here so drift fixes touch one package.
- **`store`** — SQLite state: albums, media items, selections, sync runs.
- **`syncer`** — pure orchestration: diff upstream listings against the store, plan work,
  run the download pool, verify, record. Depends on `gphotos` and `store` through small
  interfaces so it is testable with fixtures.
- **`thumbs`** — thumbnail disk cache and fetch orchestration for the web grid (§11).
- **`web`** — the curation and admin front-end over `store` (plus `gphotos` for on-demand
  refresh, `thumbs` for images, `auth` for the re-auth flow). Replaces the former `tui`.
- **`daemon`** — scheduling loop, notification hook execution, health state; starts the
  web server.

The earlier design ran the curation UI and the unattended syncer as *separate processes*
meeting in SQLite. That split is gone: one daemon serves the web UI and runs the
scheduler, so selection edits are ordinary in-process state changes and most of the
cross-process coordination machinery disappears (§4).

## 4. The sync set and the review queue

Curation's output is a persisted **sync set**; the scheduler's input is that sync set.
This survives the TUI's removal unchanged, because it was never about the UI — it is what
makes unattended sync meaningful.

### What the sync set is

Selection is **rule-based per album, with optional per-item pick lists** — not a frozen
snapshot of item ids. Concretely, in SQLite:

- Each album has `sync_mode`: `none` (default), `all`, or `picked`.
  - `all`: the album is followed. Items added to it later are downloaded automatically on
    the next run. This is the normal case.
  - `picked`: only items the user explicitly marked inside the album are synced.
- A virtual entry **`[Library]`** appears at the top of the album list and can itself be
  set to `all` (whole-library backup via date-paged timeline enumeration) — same machinery,
  special enumerator. *Built,* with two deviations. It is a real `albums` row under the id
  `library` rather than the empty string first proposed, because `''` already means "no album
  covers this item" in the download path and the two must not be confused. And it carries a
  **date to start from**, which bounds the listing as much as the download: the timeline
  arrives newest first, so a walk that has fallen behind the date can stop rather than page
  through a hundred thousand items to learn nothing. `picked` is not offered for it — 122,331
  items is not a grid anyone curates — but nothing in the store forbids it.
- Per-item marks live in `media_selection(media_key, selected)` and only matter for
  `picked` albums.

### What happens when contents change after curation

| Upstream event | `all` album | `picked` album |
|---|---|---|
| New item appears | Downloaded next run | Recorded, marked `needs_review`, **not** downloaded; surfaced as a badge in the web UI, on the review queue page, and in the sync summary notification |
| Item removed from this album | Local file kept forever; the membership goes, so it leaves this album's symlink view and, unless another followed album holds it, the sync set | Same |
| Item removed from every album | Local file kept; row marked `missing_upstream` with timestamp; surfaced in the web UI and `status` (see §9, Reconcile). Only `gpb duplicates --delete` ever removes one, and only when the same photo is still backed up under another key (§14) | Same |
| Album renamed | Album id is the key; title updated, on-disk pool layout unaffected (see §8) | Same |

Backups never delete: upstream deletion is information, not an instruction.

### Coordination between curation and a running sync

Now that both live in one process, this shrinks to two rules and one residual guard:

- The web UI edits only selection fields; the syncer snapshots the whole selection in a
  single read transaction at run start. Mid-run edits simply apply from the next run.
- One sync run at a time, enforced by an in-process guard (a mutex-held "run" slot; the
  UI's "Sync now" button queues or reports "already running").
- **WAL stays, on its own merits, not by inheritance:** a sync run performs long batches
  of upserts inside write transactions, and web handlers must keep reading (album lists,
  counts, run progress) without stalling behind them. WAL gives readers-don't-block-writer
  and vice versa for the cost of two extra files; in rollback-journal mode every grid page
  load could block mid-sync. `busy_timeout` stays set as a backstop.
- **`flock` is demoted, not deleted:** the in-process guard covers the daemon, but
  `podman exec gpb gpb sync` is still a legitimate second *process* in the container. The
  exclusive `flock` on `/data/sync.lock` exists solely to make that race safe. Built as
  `syncer.AcquireRunLock`; `gpb sync` takes it before the warmup, so the second process
  refuses in milliseconds rather than after starting a browser.
- A **second** `flock`, on `/data/profile.lock`, guards the Chrome user data directory
  itself. It is a distinct resource from the run lock: `gpb albums` needs a warmup but not
  a run slot, and two Chrome instances on one profile corrupt it. `auth.Manager` takes it
  around every warmup, so the daemon and the CLI exclude each other for the seconds a
  warmup lasts and no longer.

The web UI also *reads* live state — per-album synced/pending/missing counts, session
health, last run outcome — so curation and monitoring are the same surface.

## 5. The Google Photos protocol module (`gphotos`)

What is known versus what needs a spike, stated honestly:

**Feasible, evidenced by Google-Photos-Toolkit:** album enumeration, album contents,
library timeline paging, and item metadata are available as batchexecute POSTs to
`photos.google.com/_/PhotosUi/data/batchexecute` given the session cookies plus a CSRF
token (`at` parameter) that the page embeds in `WIZ_global_data` (field `SNlM0e`). The auth
warmup therefore harvests **cookies and page globals**, not cookies alone. Responses are
the `)]}'`-prefixed nested-array format; the module maps known RPC ids to typed decoders.
Exact RPC ids and array positions are implementation-time details captured as fixtures, not
hardcoded here — they are precisely the part that drifts.

**Probable but unverified — the Phase 0 gate:** that the *original* file (the exact bytes
the web UI's Download button yields) can be fetched with a plain authenticated HTTP GET.
The old API's `=d` baseUrls did not qualify (GPS stripped, video transcoded); the web
download endpoint does, and the spike must capture, via DevTools during a manual Shift+D,
the request shape a plain client must replicate — URL scheme, which cookies, and whether
download URLs are short-lived signed googleusercontent links.

**Thumbnails — a smaller spike sub-question.** The web grid (§10) needs item thumbnails,
which the listings expose as googleusercontent base URLs with size suffixes. Unknown:
whether fetching them requires the session cookies, and whether the URLs are short-lived.
Either way the answer only shapes the `thumbs` fetch path (§11) — the app always fetches
them itself rather than handing Google URLs to the user's browser.

**Answered 2026-08-10:** the cookies are required (403 without them) and the URL carries no
signature or expiry, so it is safe to persist. Full measurements in §11.

**Fallback if the spike fails:** keep HTTP for all listing (the high-volume chatty part)
and drive the actual byte transfer through the headless browser the way `spraot/gphotos-cdp`
does (`browser.SetDownloadBehavior` + triggering the Download action + download events).
Slower, but confined behind the same `Downloader` interface:

```go
type Lister interface {
	Albums(ctx context.Context) ([]Album, error)
	AlbumItems(ctx context.Context, albumID string, pageToken string) (ItemPage, error)
	Timeline(ctx context.Context, pageToken string) (ItemPage, error)
}

type Downloader interface {
	DownloadOriginal(ctx context.Context, item MediaItem, w io.Writer) (DownloadInfo, error)
}
```

(`thumbs` declares its own one-method fetch interface where it consumes it; same
convention.)

### What the listings actually return (measured 2026-08-10 against the real account)

The album listing is not the library, and not everything it returns is an album. Both facts
were found by measurement, after the UI had already shipped a wrong answer built on the
assumption that one listing was the whole story.

**`F2A0H` — the album listing.** Returns 181 entries for this account: 132 albums and 49
*bundles*, sets of loose photos someone shared. Slot 0 tells them apart exactly — `1` for an
album, `4` for a bundle. A bundle has **no name in any response Google serves**: not the
listing, not its contents, not its own page, which Google itself heads "Shared photos". They
are not albums and are not shown as such — treating them as untitled albums told the user
they had forgotten to name a quarter of their library.

**`Z5xsfc` — the "shared with me" listing**, behind the albums page's filter chip. It is a
superset of the album listing where the two overlap: all 132 album ids, titles, item counts
and creation dates matched exactly. It also returns **18 albums holding 3,714 photos that
`F2A0H` never mentions** — albums other people shared, including the one the user reported
as wrongly "untitled". It is callable from plain `net/http` like the rest; its first page
needs a **null** cursor (an empty string is refused), and the continuation token is a bare
string at index 1. Its entries put the metadata record in a single-key object at the *end*
of the entry, and entry length varies by album kind (12 slots or 9), so it is read from the
end rather than by fixed index.

Neither listing says whether one of its entries is the reader's own or someone else's — the
same entry shape covers both. Which listing first claimed an id is what separates them, so
the sync reads `F2A0H` first and lets it claim; anything new in `Z5xsfc` is shared with the
account. Note the consequence: `own` means "the album listing knew it", not "the user owns
it" — by owner gaia id only 51 of those 132 are actually theirs, the rest being collaborative
albums they are a member of.

The two listings use **disjoint id namespaces** (70-character ids in `F2A0H`, 44-character
in `Z5xsfc`) and issue **different media keys per share identity** for identical content. One
album in this library exists as both a bundle and a named shared album; following both would
download its contents twice. That undercounted badly: the album listing and the library timeline
disagree the same way, so a library followed alongside its albums held 20,795 photos twice or
more — 626 GB of a 1.4 TB pool, measured 2026-09-22. The pool now shares such files as hardlinks
(§8).

**People.** Slot 10 of an `F2A0H` entry is the list of people an album or bundle belongs to,
first the one it came from (id at `[1]`, display name at `[11][0]`); it decoded on all 181
entries. `Z5xsfc` entries carry no person at all, so albums shared with the account cannot
name who shared them. Telling the account holder apart from everyone else needs the
signed-in gaia id, which the page shell carries in `WIZ_global_data` field `S06Grb` — the
warmup harvests it alongside the CSRF token. Its absence is never fatal: it decides a
caption, not access.

**`lcxiM` — the library timeline**, the rpc behind photos.google.com's own main scroll, found
by recording that page's batchexecute traffic through DevTools. This is the only listing that
reaches a photo belonging to no album, and for this account that is most of them: it reports
**122,331 items**, against roughly ten thousand across every album. Pages are **300 entries**,
newest capture first, and the cursor is the first request argument (`[cursor, null, null,
null, 1, 1, null]` — the two flags are always 1 and the time bounds the page leaves empty mean
"from the newest"). Three consecutive live pages walked strictly backwards in time, so the
cursor continues rather than restarting.

Its entries are **the same media record `snAcKc` returns** — media key, thumbnail, capture and
upload times, timezone, dedup key, video metadata, all in the same slots — so one decoder
serves both. Only the page wrapper differs: entries at slot 0 and cursor at slot 1, with no
album record, because the library is not a thing with a title.

Downloading one of these needed a correction: `VrseUb` takes an album id for its permission
check, and a photo in no album has none to give. A **null** album id mints a URL; an empty
string is refused. The two were previously conflated, so the client now sends null for "no
album" — verified end to end on a real library photo, which arrived as its original 1.8 MB JPEG.

**`rJ0tlb` — the timeline index** behind the scrubber rail: a total item count and date ranges
with per-range counts (`[fromMs, toMs, count, 1]`). Not used, but it is where a "how much is
there" figure would come from without walking the library.

**Drift detection:** every decoder validates shape strictly (expected array arity, id
formats, non-empty required fields — but note the Phase 0 spike found album *titles* are
legitimately null for untitled albums, so "required" must be established against real
captures rather than assumed) and on mismatch returns a distinct `ErrProtocolDrift`, rather
than limping on with partial data. The error names the position it walked to *and* prints a
skeleton of the whole payload — arity and types, never values, so it can travel in a log
line without carrying the user's library with it. The skeleton is there because the position
alone underdescribes the failure: "found nothing at `snAcKc[1]`" reads identically whether
Google sent `null`, `[]`, `[null]`, or an array whose second slot has moved, and those are
four different bugs with four different fixes.

**An empty album is not drift**, though it was indistinguishable from it until a real one turned
up. Google answers an album holding nothing with the same six-slot page as any other — cursor,
album record, the lot — and simply nothing where the entries array goes, rather than an empty
array. Measured 2026-09-10 against a real one: `[null,null,str,[…40],null,num]`, beside a
six-item album's `[null,[…6],str,[…43],null,num]`. The decoder reads a missing entries array as
no items *when the album record beside it is present*, and as drift when it is not. That
condition is the whole of the safety: on its own, a missing entries array says "this album is
empty" just as convincingly when the entries have moved to another slot, and a run would write
off an album's entire contents on the strength of it.

So a walk that listed nothing asks for a second opinion before anything is written off.
`reconcileLibrary` has had a rule of this shape from the start, for a different reason: an
account under backup is never empty, so a timeline that lists nothing is a failure wearing a
success's clothes. An album may perfectly well hold nothing, so the question there is not
whether the walk listed anything but whether it agrees with what Google said it would. The
album listing at the top of the run carries Google's own count. Nothing listed against a count
of nothing is an empty album, and reconciling drops the links it no longer has; nothing listed
against a count of twenty-four is a well-formed page telling a lie, and since every album with
contents would hit that at once, the run stops there rather than stepping over it.

**What a run does about drift depends on how much of it there is.** A single album whose
contents will not decode is stepped over: the run records which album it was, walks the rest,
and finishes `partial` with the skipped albums named in its detail line. Stepping over is
safe only because a listing that failed returns before reconciling, so a skipped album keeps
every link it has and merely goes another day unrefreshed — the early return in `listAlbum`
is load-bearing for the skip as well as for itself. If *no* followed album decoded, the
decoders are wrong rather than the album, and the run fails as `drift`: a run that read
nothing, reported as a success, would look exactly like an account with no photos in it,
which is the one reading strict decoders exist to prevent. The rule is that plain — whether
anything decoded — with no threshold to tune and no count to get wrong.

Only drift is stepped over among failures. A rejected session means the account is signed out
and the next four hundred albums would fail identically; a cancelled context means the daemon
is stopping. Neither improves for being asked again four hundred times. The library timeline
is not skipped either: it is one listing rather than one of four hundred, so there is nothing
left to salvage behind it.

**A followed album Google has stopped listing is not walked at all.** Following outlives
listing — nothing clears `sync_mode` when an album is deleted or a share is withdrawn — so
its id would otherwise be asked for on every run for ever, and the answer would not be a
listing of anything. The refresh at the top of each run is what knows: every album Google
still names carries that refresh's instant in `last_seen_at`, and one that does not has gone.
The run reports it, says to unfollow it, and costs one request less rather than one more.

Believing that requires the listing to be worth believing, and the count of albums Google
named is what says so. A followed album missing from a listing of two hundred has gone. A
followed album missing from a listing of *none* says only that the listing came back empty,
and acted on, it would leave the user with a backup that had quietly stopped walking
anything — so a listing that named no albums at all fails the run instead. The count that
went missing cannot make this distinction: it is "all of them" either way.

The **canary** — fetching page one of a designated small album before each sync, so drift is
caught by one request instead of mid-run — is **not built**. Stepping over a drifted album
took the urgency out of it, since a run no longer dies at the first bad album; but a run
against genuinely drifted decoders still walks every followed album before concluding as
much, and that request budget is what a canary would save.

*Decided against, 2026-09-22.* The budget is small: decoders that no longer fit fail on each
album's first page, so the whole walk costs one request per followed album — under two minutes
at the sync bucket's 2 req/s — and the album listing that opens every run already exercises the
album decoder. Against that, a canary would have to treat its one album as speaking for all of
them, and the album that drifts alone is exactly the case stepping over was built for: a canary
that happened to pick it would end a run the walk would have finished.

Writing the offending payload to a file for later study is **not built** either. The skeleton
in the error is what a maintainer actually reads, and it reaches them through the log and the
run page without a new directory to secure: a whole payload is media keys, signed URLs and
album titles, which is to say the library itself, and it would want the same care as the
Phase 0 captures for the sake of a debugging aid nobody has yet needed.

The HTTP client sends the same User-Agent string as the profile's Chrome — read from the
running browser at each warmup, not baked into the binary, so Chrome package upgrades
(§13) never cause the fingerprint to diverge (Google associates sessions with client
fingerprints; diverging invites re-auth challenges). It shares a `cookiejar` seeded from
the browser export.

## 6. Hard problem: auth bootstrap and session lifetime in a container

### Bootstrap options considered

1. **Log in on a desktop, copy the Chrome profile to the server. Rejected.** Chrome
   encrypts the cookie store with an OS-keyring-derived key: a macOS profile is bound to
   the Keychain and is unreadable elsewhere; Linux desktop profiles are bound to
   gnome-keyring/kwallet unless Chrome ran with `--password-store=basic`. Cross-machine
   profile copying only works between identically-configured Linux environments — too many
   sharp edges to be the recommended path.
2. **X11 forwarding from the server (`ssh -X`). Rejected.** Requires an X server on the
   client, slow, brittle, terrible on anything but Linux desktops.
3. **Expose the container's CDP port and interact via `chrome://inspect` screencast.
   Rejected.** Works, but the CDP port is unauthenticated total browser control, and the
   screencast UX for a 2FA login is poor.
4. **Recommended: headful Chrome *inside* the container, presented as a page of the
   admin web UI.** The stack is Xvfb + x11vnc + websockify with the noVNC client assets
   served by the app itself — but unlike the earlier design there is no separate published
   port and no separate service the user has to know about. The `/reauth` page of the web
   UI (§10) starts the stack on demand, embeds the noVNC canvas, and proxies the VNC
   websocket through the app's own authenticated session; websockify binds to
   `127.0.0.1` inside the container and is never reachable directly. The user completes
   Google login (password, then the approval prompt on their Android phone) in that
   canvas, and the profile lands directly on the persistent volume where the daemon needs
   it — no copying, no keyring coupling. Chrome runs headful with
   `--disable-blink-features=AutomationControlled` and `--password-store=basic`.
   Because this page exposes a fully authenticated Google browser, its lifecycle is
   deliberately restrictive — see §15, "The re-auth page".

   Portability corollary: because the profile is created *inside the container image's
   Linux with `--password-store=basic`*, running the identical image on a desktop
   (`podman run -p 8080:8080 -v …:/data gpb`) and completing the login there, then
   transferring the `/data` volume to the server, also works — a useful fallback if Google
   refuses the login when it originates from the server's IP.

   The old caveat about passkey-only accounts is resolved: the account uses password +
   phone-prompt approval, which needs nothing from the machine running the browser.

### Ongoing session lifecycle

- **How long it lives.** Community experience with gphotos-cdp-style persistent profiles:
  sessions survive for months *provided the browser exercises them regularly*. Google
  rotates session cookies (the `__Secure-*PSIDTS` family, roughly daily); the rotation
  happens as a side effect of the browser loading a Google page with the profile. A profile
  left cold for weeks risks invalidation. Treat the exact rotation behaviour as observed
  folklore to be confirmed in the spike, and design for it:
- **Keepalive is decoupled from sync.** The daemon runs an auth **warmup** at least every
  `keepalive_interval` (default 12h) even when no sync is due: launch Chrome on the profile —
  headful on a virtual display of its own where there is no screen, for the reason recorded
  below; `--headless=new` on a workstation that has one — navigate to
  `photos.google.com`, and assert logged-in state (final URL still on photos.google.com,
  not redirected to `accounts.google.com`; the spraot fork additionally watches for
  `signin/rejected`). The browser executes Google's own refresh JavaScript and persists any
  rotated cookies into the profile. Warmup then exports the session:

```go
func exportSession(ctx context.Context) (Session, error) {
	var wiz map[string]any
	var cookies []*network.Cookie
	err := chromedp.Run(ctx,
		chromedp.Navigate("https://photos.google.com/"),
		chromedp.WaitReady("body"),
		chromedp.Evaluate("window.WIZ_global_data", &wiz),
		chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			cookies, err = storage.GetCookies().Do(ctx)
			return err
		}),
	)
	return newSession(cookies, wiz), err
}
```

  (`storage.GetCookies` from `github.com/chromedp/cdproto/storage` is the current API; the
  `network` variant is deprecated.) The exported `Session` lives in memory for the run;
  the durable credential is always the profile directory itself.
- **A check that could not be made is tried again soon.** The interval counts from the last
  warmup anyone made, the one at the start of a backup run included. After a warmup that ends
  in `WARMUP_FAILED` the next one comes 5 minutes later, then 15, then an hour, and only then
  falls back to `keepalive_interval`; those waits are `schedule.warmup_retries`. Measured 2026-12-22 on the home server: every warmup
  that could not be made, in the daemon's log and in its run history, was Chrome starting more slowly than chromedp's own
  limits allow (20 s to print its DevTools address, 10 s to answer on it). Those limits are
  now a minute and 30 s, and are the `[browser]` settings `start_timeout` and
  `connect_timeout`, with `warmup_timeout` bounding a whole attempt. When only the next keepalive tried again, a slow start kept the
  "needs attention" warning on for up to twelve hours, and a press of "Check now" cleared it
  every time.
- **A page Google did not send is not a verdict.** A container on a bridge network finishes
  setting up its IPv6 address about 1.7 s after it starts, and Chrome treats that as a changed
  network, just as the startup warmup is loading its page. Measured 2026-12-24 on the home
  server, the first day gpb shared a network with its search and face services: one restart lost
  the page to `ERR_NETWORK_CHANGED`, and one got the copy Photos had stored in the browser, which
  has no batchexecute token. The first turned Chrome's sandbox off until the next restart; the
  second was reported as a sign-out, which nothing checks again for twelve hours. Both now count
  as a Google that was not reached: the warmup is tried once more straight away with the sandbox
  as it was, and after that it is a check that could not be made.
- **Sync-time flow.** Every sync run begins with a warmup, so the HTTP client always
  starts with fresh cookies and a fresh `at` token.
- **Staleness detection in the HTTP client.** Mid-run, credentials are considered stale
  when a request draws a redirect to `accounts.google.com`, a 401/403, or an HTML login
  page where batchexecute framing was expected. Reaction: pause workers, run one fresh
  warmup, rebuild the session, retry the failed request once. If the warmup itself cannot
  reach a logged-in state, the run stops.
- **When a human is genuinely needed.** The daemon enters `AUTH_REQUIRED`: syncs are
  suspended (keepalive attempts continue at a gentle rate in case the state heals) and the
  notification hook fires with event `auth_required` and a message containing the direct
  link to the re-auth page (`{external_url}/reauth`). The intended flow is one device:
  the user taps the link on their Android phone (on the home Wi-Fi), logs into the web UI,
  starts the browser login on the `/reauth` page, and the Google approval prompt lands on
  the same phone. `gpb status` says so in one line, and the container healthcheck goes
  unhealthy so it is visible in `systemctl --user status` and podman. The next warmup
  notices the restored session and resumes automatically. Re-auth is expected a few times
  a year, not weekly — if it becomes weekly, that is a signal Google is flagging the
  automation and the polite-rate settings need revisiting.

### What actually keeps a session alive (measured 2026-08-10 on the Fedora box)

The bullets above were written from folklore. Six consecutive interactive sign-ins on the
deployed server were each signed out of every Google property within two minutes, while the
identical code on a Mac held a session for days. What the measurements found:

- **The browser must be Google Chrome, not Chromium.** This was the whole cause. Chromium is
  built without Google's API keys and tells every site it is "Chromium"; Google's account
  machinery answered its request to `accounts.google.com/RotateCookiesPage` — the endpoint that
  keeps a signed-in session current — with `401`, every time, and deleted the `.google.com`
  session cookies. Installing `google-chrome-stable` in the image, at the *same version number*
  as the Chromium it replaced, turned that `401` into a `200` and the sessions have held since.
  The `Dockerfile` says so at the `ADD` line; do not "simplify" it back to `apt install chromium`.
- **The warmup must not read the page out of the disk cache.** The login browser leaves a fresh
  `photos.google.com` shell behind, batchexecute token and all. A warmup moments later served
  from that cache reports a live session Google was never asked to confirm, and the next one,
  past the cache, finds the account signed out. `network.SetCacheDisabled(true)` is not an
  optimisation; without it the health check is measuring itself.
- **The warmup browser must be allowed to do background work.** `chromedp.DefaultExecAllocatorOptions`
  is Puppeteer's list, meant for scraping a page and leaving, and its first entry is
  `--disable-background-networking` — which switches off the account-consistency machinery this
  browser exists to run. `browserOptions` therefore builds its flags from nothing.
- **The browser must be asked to shut down, not killed.** Chrome batches cookie writes in memory
  and commits them on a timer far longer than a warmup lives, so a `SIGKILL`ed browser persists
  nothing it learned. `closeBrowserCleanly` sends the CDP `Browser.close` command and waits.
- **Diagnosis needs the redirect trail, not the final URL.** A `302` away from
  `photos.google.com` and a `200` on it that then hands off in script land end in the same place
  and mean opposite things. `documentTrail` logs every top-level document with its status and
  whether it came from cache; it is what found the `401`, after the final URL had been read as
  evidence for three wrong theories in a row.

Two things were built on theories this displaced and have since been removed: a settle delay
before tearing down the login browser, and a wait for the freshness cookie to rotate and reach
disk before closing the warmup. The headful warmup below is the last survivor of that group and
is still unmeasured.

## 7. State store and data model

**Decision: SQLite via `modernc.org/sqlite`** (pure-Go, CGO-free port; driver name
`"sqlite"`; DSN pragmas like `?_pragma=busy_timeout(10000)&_journal=WAL`).

- Why SQLite at all, versus JSON files or bbolt: the store must answer set-difference
  queries over ~10⁴–10⁵ rows (what is selected but not downloaded, what vanished upstream,
  what failed fewer than N times), act as a crash-safe resumable work queue, and be
  inspectable ad hoc (`sqlite3 state.db` when something looks wrong). That is exactly a
  relational workload; hand-rolling it over flat files is more code and less safety.
- Why modernc over `mattn/go-sqlite3`: no CGO means a trivially static binary and a
  clean cross-compile; the performance delta is irrelevant at this scale.
- Migrations: embedded ordered `.sql` files applied by a 30-line migrator keyed on
  `PRAGMA user_version`. No migration framework.
- What deliberately does **not** live here: web UI sessions (in-memory only — a daemon
  restart logs the single user out, which is acceptable; see §15) and the thumbnail cache
  (plain files with no index table, §11).
- **A walk records what changed, not what it saw.** The one thing a nightly run has in
  quantity is items it already knows about — 97,860 re-listed on a 52,608-item library — and
  writing every one of them back to say "still here" cost gigabytes of block I/O a day once
  SQLite's write-ahead log had journaled the pages: measured 2026-10-07, 27 MB/s sustained
  and 11 GB inside one run, on a day whose real work was three downloaded files. Seen-ness is
  therefore no longer a column. A walk keeps the set of what it went past in memory, reads
  the membership before it starts, and hands the store only the members that differ; an item
  the listing describes exactly as the store already holds it is left alone as well. The
  second identical walk over a library changes no item or membership row, and
  `TestAWalkOverUnchangedContentsChangesNothing` is that claim as a measurement, read off
  SQLite's own change counter.

```sql
CREATE TABLE albums (
    id            TEXT PRIMARY KEY,          -- Google album key; 'library' row = [Library]
    title         TEXT NOT NULL,
    item_count    INTEGER,
    sync_mode     TEXT NOT NULL DEFAULT 'none',  -- none | all | picked
    created_at    TEXT,                          -- Google's date for the album
    kind          TEXT NOT NULL DEFAULT 'own',   -- own | shared | bundle | library (§5)
    cover_url     TEXT NOT NULL DEFAULT '',
    owner_name    TEXT NOT NULL DEFAULT '',      -- who it came from; '' when unknown
    owner_is_account INTEGER NOT NULL DEFAULT 0, -- resolved at sync time against WIZ S06Grb
    since_date    TEXT,                          -- library only: oldest capture worth walking
    new_only      INTEGER NOT NULL DEFAULT 0,    -- library only: stop at the first page held
    weekly_full_walk INTEGER NOT NULL DEFAULT 1, -- library only: still walk it all once a week
    walked_in_full_at TEXT,                      -- library only: the last walk not stopped early
    first_seen_at TEXT NOT NULL,
    last_seen_at  TEXT NOT NULL,
    last_synced_at TEXT
);

CREATE TABLE media_items (
    media_key     TEXT PRIMARY KEY,          -- Google media key (the /photo/{id} id)
    filename      TEXT NOT NULL,
    captured_at   TEXT,
    size_bytes    INTEGER,
    sha256        TEXT,
    state         TEXT NOT NULL DEFAULT 'discovered',
                  -- discovered | queued | downloading | done | failed | missing_upstream
    fail_count    INTEGER NOT NULL DEFAULT 0,
    local_path    TEXT,
    first_seen_at TEXT NOT NULL,
    downloaded_at TEXT,
    missing_since TEXT,
    needs_review  INTEGER NOT NULL DEFAULT 0   -- feeds the web review queue (§10)
);

CREATE TABLE album_items (
    album_id   TEXT NOT NULL REFERENCES albums(id),
    media_key  TEXT NOT NULL REFERENCES media_items(media_key),
    PRIMARY KEY (album_id, media_key)
);

CREATE TABLE media_selection (
    media_key TEXT PRIMARY KEY REFERENCES media_items(media_key),
    selected  INTEGER NOT NULL               -- only consulted for 'picked' albums
);

CREATE TABLE sync_runs (
    id          INTEGER PRIMARY KEY,
    started_at  TEXT NOT NULL,
    finished_at TEXT,
    outcome     TEXT,                        -- ok | partial | auth_required | drift
                                             -- | interrupted | error
    listed      INTEGER, downloaded INTEGER, failed INTEGER, bytes INTEGER,
    error       TEXT                         -- the failure, the albums skipped, or both
);
```

Items belong to many albums; `album_items` is the join. An item selected through any
followed album is downloaded once and recorded once.

## 8. On-disk layout and metadata preservation

```
/photos/                          (the backup volume — big, user-facing)
  pool/2024/2024-06/AF1QipN…_IMG_2041.HEIC
  .tmp/                           (same filesystem, for atomic rename)
/data/                            (state volume — small, private, mode 0700)
  state.db  state.db-wal
  state.backup.db                 (VACUUM INTO copy, weekly and after an erasure, §14)
  chrome/                         (Google Chrome, fetched on the first start, §13)
  profile/                        (Chrome user data dir)
  cache/thumbs/                   (grid thumbnails; disposable, LRU-capped, §11)
  config.toml
  sync.lock
```

Host side these are bind mounts from local disk on the Fedora box — proposed
`/srv/gpb/photos` and `/srv/gpb/data`, mounted with SELinux `:Z` labelling (§13).

- **Pool, keyed by capture date, filename prefixed with a truncated media key** to make
  names collision-free and stable across album renames. Items without a capture date fall
  back to upload date, else `pool/unknown/`.
- **Originals are byte-for-byte untouched** — that is the entire point of the web download
  path. EXIF (including GPS) lives inside the files; nothing is rewritten.
- Google-side metadata that is *not* inside the file lives in SQLite only: album membership,
  Google's capture time, and when an item went from Google. Descriptions and the per-photo
  favourite flag were once listed here too; the listing decoders have never read either, so the
  store does not hold them. No sidecars are written (§19, question 8).
- **Album-structured browsing** lives at `/photos/albums/<title>/`, one entry per followed
  album, each holding one **symlink** per downloaded item named as the camera named it. The
  pool plus the DB remains the backup; this tree is a convenience and holds nothing that is
  not derivable from the store, which is what makes rebuilding it wholesale safe.
  - **Symlinks, not the hardlinks originally sketched.** Hardlinks would be
    indistinguishable from real files and immune to dangling, but they are same-filesystem
    only and — the deciding point — a hardlink is a second *reference to the data*. Pruning
    a link tree made of hardlinks means calling `unlink` on something that is, as far as
    the filesystem is concerned, the photo. A symlink tree can only ever lose pointers.
  - **Targets are relative** (`../../pool/2024/2024-03/…`). The daemon writes them as
    `/photos/...` inside the container while the host browses the same tree at
    `/srv/gpb/photos/...`; absolute targets would dangle on one side or the other. Relative
    targets also survive the whole photos directory being moved.
  - **Names are the original filename**, disambiguated as `IMG_2041_<9 key chars>.HEIC`
    only when two items collide inside one album. The media-key prefix stays a pool concern.
  - **Pruning only ever removes symlinks and the directories holding nothing else.** A
    directory containing a real file is left entirely alone: this tree is disposable, but a
    file someone put there by hand is not, and a convenience feature must not be able to
    delete data.
  - Rebuilt after every run and whenever a sync mode changes, so an unfollowed album's
    folder disappears when the user says so rather than at the next sync. A rebuild failure
    is logged, never fatal — the backup succeeded.
- **Hardlinks do belong in the pool itself**, for the opposite reason. When a download hashes to
  the bytes of a file already held under another key, its pool name becomes a second name for
  that file — after the held one is re-read and found intact, since linking to a rotted copy would
  throw away the good bytes just fetched. Here both names are real backups of the same photograph,
  so removing either (a write-off cleaned up by `gpb duplicates --delete`, say) must leave the
  other, which is exactly what a hardlink does. Each key keeps its own row and its own name. A
  link is made under a temporary name and renamed over the target, so a name is never missing;
  and `verify` hashes each file once however many names it has. Two workers that fetch the same
  bytes in the same moment both miss each other and commit two files, so every backup ends by
  linking whatever copies are still separate files — holding the run's slot and its lock, since
  it renames over pool names — and the first backup after an upgrade converts every copy an older
  release made, hours of reading on a large library, cut short and resumed if it has to be. The
  Review page's button and `gpb duplicates --link` do the same pass on demand. The page shows a
  count the runner keeps rather than one it makes: counting took 0.66 s of the store's single
  connection at 97,000 items (measured 2026-09-23), which is the Review page stall of 0.3.2 over
  again. Anything that copies the pool elsewhere needs to preserve hardlinks (`rsync -H`) or it
  will store the shared photos twice again.
- **Write protocol:** download to `/photos/.tmp/<media_key>.part`, hash while streaming,
  verify length against the listing metadata (and Content-Length), `fsync`, then `rename(2)`
  into the pool and update the DB row. The rename is the commit; a crash leaves only a
  `.part` file, which startup reconciliation deletes or resumes.
- Both volumes are local filesystems on the server, which the concrete deployment already
  satisfies. One standing constraint if things ever move: SQLite WAL, `flock`, and the
  atomic-rename write protocol all rely on local-filesystem semantics — do not relocate
  `/srv/gpb` onto NFS/SMB later.

## 9. Sync engine

A run is: **warmup → list → plan → download → report.** (The canary once planned between
warmup and list was decided against; §5 says why.)

- **List:** enumerate albums (upsert all, so the web UI is always current), then page
  through each followed album and, if `[Library]` is followed, the timeline. Record only
  what has changed: an item the listing describes exactly as the store already holds it, and
  a membership that is already there, are both left alone. Seen-ness is not stored at all:
  the walk already holds in memory the set of what it went past, which is all a last-seen
  column was ever written to reconstruct.
- **Looking only for what is new:** the library walk was half of every night — 6m49s of a
  13m42s listing on 2026-10-07, 52,403 items in about 175 pages — to find what was new at
  the top, which that week was between none and 36 items a night. With `new_only` set it
  stops at the first page every item of which the library already held, which on a quiet
  night is one page. The timeline is ordered by capture date, not upload date, so this
  misses a photo uploaded with an old date (a scan, an import, a photo saved from someone
  else's album): it lands below where the walk stops. That is what the weekly whole walk is
  for, and it notices deletions further back too; it can be turned off, which is the user
  choosing never to learn of either. Moving the date bound, or following the library again,
  forgets the last whole walk, so the next walk is a whole one weekly walk or not: what the
  change asks for lies below where a nightly walk would stop. A page with no dated item is
  no ground to stop on, since it cannot say where in the timeline it is. Albums are still
  walked whole every night — they are the other half of the run, and the same trick would
  need a signal for "this album changed" that the album listing does not obviously give.
- **Plan:** pure function from store state to a work list — selected ∧ not `done` →
  download; selected ∧ `done` but file missing on disk → re-download; new in `picked`
  albums → `needs_review`.
- **Reconcile:** a full album listing that omits an item proves the item has left *that
  album*, and the membership row goes. It proves nothing about Google: `missing_upstream` is
  set only when no other album still lists the item. The library counts as one of those
  albums. What the walk proves follows from the difference between the membership it read
  before it started and what it went past, so it is the walk that decides what it vouches
  for and the store that is told. The library's walk is reconciled too — otherwise a
  deletion would be undetectable for the majority of a library that is in no album — but
  only over the stretch of timeline the walk can vouch for: at or above the date bound, plus
  48h of clearance when the walk stopped there rather than reaching the end, because capture
  times carry the camera's own timezone and wobble out of order around the boundary. A walk
  that stopped at photos it already held vouches the same way, from the oldest capture on
  its last page plus the same 48h. Below that, and for items whose capture date Google never
  reported, the walk skipped rather than missed them, and the conservative failure (keeping
  a photo Google deleted) costs disk while the aggressive one (writing off a photo that is
  still there) costs the backup. A walk that listed nothing reconciles nothing: an empty
  timeline is a failure, not an empty account. A partial listing must never reach this step
  at all.
- **Edits upstream:** Google Photos keeps the original alongside edits. Which variant the
  download endpoint returns for edited photos is settled in the spike; v1 policy is
  **first-downloaded bytes are kept and never silently replaced** (open question).
- **Resume after interruption:** the queue is DB rows, so a killed container resumes where
  it stopped. Large video downloads attempt HTTP `Range` resume of the `.part` file when
  the server advertised `Accept-Ranges`; otherwise restart that file.
- **Concurrency and politeness:** listing is sequential (one page in flight). Downloads run on
  a small worker pool (default 3) behind one global token-bucket limiter (default 2 req/s)
  shared with listing. Failures back off exponentially with jitter (1s → 2min), honour
  `Retry-After`, and a circuit breaker aborts the run after N consecutive failures (default 8)
  rather than grinding against a broken or throttling server. A failure that repeats, word for
  word, the protocol drift or the unrecognised content host an item already failed with is kept
  out of that count: it is evidence about the item, not about the server. So is an item skipped
  because the album it was queued for was unfollowed mid-run, which is decided before any
  request. Measured 2026-10-25 to 10-28: a dozen videos Google would not mint a URL for came
  back first every night as the backlog, eight of them in a row tripped the breaker, and the
  cancelled run listed and backed up nothing for four nights. Either failure on an item with no
  history still counts, because that is what a change on Google's side looks like — and left
  uncounted it would charge every item in the library a failure a night, writing the whole
  library off within five. The rule has a price when Google does change something for good:
  from the second night every item already charged is asked again before eight fresh ones trip
  the breaker, so a lasting change writes off about eight items a night where the old count
  wrote off about two. That is bounded, and every one of those nights ends as `drift` (or
  `error`, for a host), which the Home Assistant alert announces. Defaults are deliberately
  timid; a personal backup does not need to be fast.
- **Thumbnail traffic is budgeted separately.** Interactive grid browsing fetches
  thumbnails through its own, more generous limiter (§11) rather than the sync bucket —
  it is human-paced and indistinguishable from what the real web app generates while
  scrolling, whereas the sync bucket exists to keep *bulk automated* traffic boring. The
  two never compound badly in practice: thumbnails flow only while a person is actively
  clicking around the UI.

## 10. The web UI

### Technology: `html/template` + `embed.FS` + one small vanilla JS file

Requirements, honestly sized: one user, on a LAN, roughly seven screens, of which exactly
one (the item grid) needs client-side interactivity. That is a server-rendered
application:

- **Server-rendered pages** from `html/template`, templates and static assets compiled in
  via `embed.FS` — the whole product stays one static binary with no node toolchain, no
  bundler, no build pipeline, and no framework churn. Routing is the stdlib mux with
  method + wildcard patterns (`GET /album/{id}`, `r.PathValue("id")`).
- **One vanilla JS file** (~150 lines) for the grid: click-to-toggle, shift-click range
  select, batched `fetch` POSTs of pick changes, and the short-poll progress block on the
  runs page. Everything else is plain HTML forms with full-page POSTs.
- **Rejected: React/Vue/any SPA.** A build pipeline, an API layer, and client-side state
  management for a single-user LAN admin tool is precisely the over-engineering the house
  rules prohibit.
- **Considered and not taken: htmx** (verified current: v2, a dependency-free single
  script, no build step). It would be a defensible middle ground, but its value is
  avoiding hand-written fetch calls — and the grid's range-selection logic needs
  hand-written JS regardless, at which point one small file covers everything htmx would.
  Revisit only if the vanilla file sprawls past a few hundred lines.
- **Live regions over one websocket** (settled 2026-08-13, after a spell of 3-second
  polling). The daemon says what changed and each open page re-fetches only the region that
  changed; `live.js` holds the socket and a backoff loop for reconnecting. The protocol is
  strictly server-to-client, which is exactly what Server-Sent Events are for, and SSE would
  have needed no library and no backoff loop — browsers reconnect it themselves. Websockets
  were kept anyway: `gobwas/ws` is already in the module graph through chromedp, so it costs
  no dependency, and the rewrite would buy identical behaviour. Revisit if a reverse proxy
  ever goes in front, where SSE is the friendlier of the two.

```go
mux := http.NewServeMux()
mux.Handle("GET /{$}", requireSession(albumsPage))
mux.Handle("GET /album/{id}", requireSession(albumPage))
mux.Handle("POST /album/{id}/mode", requireSession(setAlbumMode))
mux.Handle("POST /album/{id}/picks", requireSession(updatePicks))
mux.Handle("GET /thumb/{key}", requireSession(thumbHandler))
mux.Handle("GET /reauth/ws", requireSession(reauthVNCProxy))

protection := http.NewCrossOriginProtection()
srv := &http.Server{Addr: cfg.Web.Listen, Handler: protection.Handler(mux)}
```

### Pages and flows

- **`/login`** — the only unauthenticated page. Password form → argon2id verify → session
  cookie → redirect to the originally requested page. Failures are rate-limited (§15).
- **`/` — Albums.** A table: album title, item count, `sync_mode` selector
  (none/all/picked, a plain POST form per row), synced/pending/failed counts, and a
  `needs_review` badge. The `[Library]` pseudo-row sits on top. A "Sync now" button asks
  the daemon for an immediate run (reports "already running" when it is). Works entirely
  without JS.
  *Built,* with three deviations. **(a)** A **Backed up first** toggle leads each table
  with the albums being backed up, under whichever column is sorted: with 181 albums and a
  handful followed, title order buries the only rows worth watching. It is on by default, kept
  in the URL as `group=followed` or `group=none` on every link and form, and remembered per
  browser in a `gpb_albums_group` cookie for the links that say nothing, such as the one in the
  top bar. The first version pinned followed albums only while no heading had been clicked. That
  hidden rule left the "Created ▾" arrow lying about the order on screen, and vanished on the
  first click of a heading; a control that can be seen and switched off does neither. **(b)** A
  "Refresh album list" button was added — without it a fresh install shows an empty table
  and no way forward, since nothing populates `albums` until Google is asked. **(c)** No
  `[Library]` row *in the table*: it is a card above it instead. It is the only entry carrying a
  date, it has no cover, owner or creation date to sort by, and "back up everything" deserves to
  be read before it is clicked. The page polls itself every 5s *only* while a run is in flight,
  so a reload never lands under someone mid-selector. The session status page moved to
  `/status` to give `/` up to the albums, as the routing above intends.
  Four further additions came out of using it against the real library (§5 for the protocol
  behind them). **(d)** A **Created** column, and every column is a sortable heading: 199 rows
  are not browsable in one fixed order, and creation date is the only thing that says which of
  two similarly-named albums is the one being looked for. **(e)** Each row carries its **cover
  image**, served through the same cache as the grid (§11) under the album id, because for
  rows Google gives no name to it is the only thing that tells one from the next. **(f)** The
  49 bundles are collapsed into a **"Shared photos" section** of their own below the albums —
  listed inline they were a wall of near-identical nameless rows between the albums the user
  came for. Its open/closed state is a URL parameter rather than a `<details>` element, because
  every control inside it is a link or a form POST: sorting that table, or saving one of its
  rows, would otherwise close the section the user opened to reach it. **(g)** A row with no title is labelled by who the photos came from — "Photos you
  shared", or "Shared photos from ⟨name⟩" — since that is the only distinguishing thing Google
  serves for them. On this library it separates exactly one row from the other 48, which is
  what (e) and (f) are for.
- **`/album/{id}` — item grid.** Server-side pagination, 200 items per page, `<img
  loading="lazy">` thumbnails from `/thumb/{key}` (§11). Per-item state badges: ✓
  downloaded, ! failed, ? needs review, † missing upstream, ▶ video. In `picked` mode each
  cell gets a checkbox overlay: click toggles, shift-click selects the range between the
  last anchor and the target (keys computed from DOM order), and changes are POSTed as
  media-key batches. **Selection state lives server-side** in `media_selection`, so page
  navigation never loses marks, and **"Select all / Clear all in album" executes
  server-side over the whole album**, not just the loaded page — on a 10⁴-item album the
  client never needs every key.
  *Built,* with three deviations. **(a)** A per-album **"Refresh from Google"** button, and
  it is not optional: nothing lists an album's items until a sync run visits it, so an album
  freshly switched to `picked` would otherwise show an empty grid and no way to fill it. It
  runs `syncer.ListAlbum` — one album, no downloads. **(b)** A picks request is filtered
  through `store.MediaKeysIn` before it is applied. The browser posts keys it claims to have
  rendered, but a request is not evidence of what was rendered, and marking items in an album
  the user was not looking at would surface months later as photos nobody asked for.
  **(c)** No per-item detail view yet — the badges and caption carry filename, date, size and
  state, which is what picking actually needs. The open-in-Google-Photos link is deferred
  with it.
  The album list gained a **"nothing picked"** badge from building this: an album in `picked`
  mode with an empty selection backs up nothing while looking, on every other column,
  exactly like a followed album whose first sync has not run.
  **Superseded in one respect (2026-09-14):** the pages of 200 are now only what a browser
  without script gets. With script, the grid — on `/album/{id}` and on `/photos`, the
  whole-library grid that was added later — is **one piece, virtualised**: the server puts the
  grid's months and their counts on the grid element (`store.EveryItemMonths`,
  `store.AlbumMonths`, over a new `captured_at` index), the script lays every row out from
  those counts before fetching anything, and only the rows near the viewport exist in the
  document, filled from `/photos/cells` and `/album/{id}/cells` — windows of 200 rendered
  through the same `gridcell` template as the page. A **rail** down the right edge carries the
  years and a drag along it lands on any month. Two consequences for the rules above:
  shift-click ranges are resolved **by the store** (`SelectRange`, the two ends in grid order)
  because the cells between may never have reached the browser; and nothing is fetched while
  the rail is being dragged or the page is still moving, because every thumbnail is one
  throttled Google request (§11) and a drag across ten years passes thousands of them.
  **(d)** Opening an album nobody has listed yet starts the listing itself rather than showing
  an empty grid and a button: arriving at a page that appears to say "this album is empty" is
  a worse first impression than a moment's wait, and the page already polls while it runs.
- **`/review` — the review queue.** All `needs_review` items, grouped by album, as a
  thumbnail grid with two actions per item (or per selection): **approve** (mark selected,
  download next run) and **dismiss** (leave unselected). Both clear the flag. This is the
  workflow for items appearing in `picked` albums after curation. Items Google has lost are a
  second section with one verb, **acknowledge**, and since 2026-09-14 a third section offers
  the written-off copies `gpb duplicates` would list (§14), with one button that does what
  `--delete` does — the page's only action that touches a file, and it never runs unasked.
- **`/runs` — sync status and history.** The `sync_runs` table rendered newest-first with
  outcome, counts, bytes, error; a live progress block (current phase, items done/total)
  while a run is active.
- **`/reauth` — Google session page.** Session state (OK / AUTH_REQUIRED), last warmup
  times, and the "Start browser login" flow that embeds the noVNC canvas. Deliberately
  locked down; full treatment in §15.
- **`/settings`** — schedule, limits, notify hook command, thumbnail cache cap. Writes
  `config.toml`; values that cannot safely apply live take effect next run and the page
  says so.
  *Built,* and it grew two things the sketch did not have. **(a)** The **Home Assistant** fields
  (§20), with the broker's connection state above them and a "Try again" that re-dials without
  changing anything — a broker refusing a credential and a broker that is simply down look
  identical until the page says which. **(b)** **How this page is reached**: the address, and
  encryption (§15). Which is also where the **Restart** button lives, at the foot of the page:
  the schedule, the limits and encryption are read once at startup, so a saved change to any of
  them needed an action a phone could take, and encryption needed one badly enough to justify
  the button on its own. It stops the daemon by signalling itself and leaves starting it again
  to whatever runs it — nothing here talks to systemd or podman, since from inside the container
  there is nothing to talk to. It appears only where `container` is set (§12), so a
  hand-started daemon is never offered a button that would strand it, and it says first what a
  restart would interrupt: a run cut off is picked up by the next one, but the reader deserves
  to know before rather than after.

Curation must not require Google to be reachable: album and item lists render from cached
store state, with an explicit per-album "Refresh from Google" action (and thumbnails
already cached keep displaying). This preserves the old TUI's offline-curation property.

## 11. Thumbnails

*Built.* The measurements below replace what Phase 0 left open.

The grid must show images the user may deliberately *not* have downloaded yet — that is
what curation is. So thumbnails come from Google, and they cannot come directly: the
user's browser has no Google session (and must never be given one), and handing out
possibly-signed, possibly-expiring googleusercontent URLs would tie UI correctness to
their lifetime. The app is always the intermediary. This is a genuinely new subsystem the
TUI never needed.

**Measured 2026-08-10, 1586 items across 10 albums.** Every item carried a thumbnail URL —
videos included, which get a poster frame. Every URL was on
`photos.fife.usercontent.google.com`, path `/<2 chars>/<62 chars>`, **no query string**.
Every one returned HTTP 403 with a tiny PNG anonymously, and `200 image/jpeg` with the
session cookies. So:

- **The cookies are mandatory**, which settles the open question: the fetch goes through the
  jar-carrying transport, and the host is pinned to a one-entry allowlist. An unfamiliar host
  is refused rather than handed the account's cookies, exactly as the download path does.
- **The URL is an opaque content id, not a signature** — no query, no expiry parameter — so
  it is safe for the store to keep. `media_items.thumbnail_url` is written by the listing and
  refreshed by every later one, which costs nothing and covers us if that stops being true.
- **The size suffix works and matters.** The bare URL returns ~90 KB at some default size;
  `=w256-h256` returns ~24 KB fitted inside a 256 box; the `-c` cropping variant returns ~33 KB
  because it fills a square. The grid crops in CSS, so the uncropped form is both smaller and
  more useful — a 3.7× saving on every one of 200 cells per page.

- **Serving:** `GET /thumb/{media_key}` behind the normal session auth. Cache hit → serve
  the file with a long `Cache-Control: private, max-age`; miss → fetch from Google via
  `gphotos` with the current session, write to cache, serve. A singleflight guard
  collapses concurrent misses for the same key (a fresh grid page is 200 near-simultaneous
  requests). Upstream failure returns a placeholder image and caches nothing.
- **One size only:** grid-sized, `=w256-h256`. No full-resolution proxying — this keeps the
  subsystem one directory of small JPEGs instead of a second download pipeline.
  *Amended 2026-12-24 (§23):* there is one size in this cache, but no longer only one size asked
  of Google. When search, faces or descriptions look at a HEIC, a video or a file that does not
  decode here, and when a person's cover is cut from one, gpb asks for a rendition of up to
  1440 px. It is used and dropped, never written to this cache.
- **Cache:** `/data/cache/thumbs/<2-hex-shard>/<sha256 of media key>.jpg`. Thumbnails are
  immutable per media key, so entries never expire on content grounds — only for space.
  Sizing: ~15–25 KB each, so a fully-browsed 10⁵-item library tops out around 2–2.5 GB, but
  the cache fills only for albums actually browsed. Default cap 1 GiB (configurable).
  *Deviation: the filename is a hash of the media key, not the key itself.* A media key is
  remote input that becomes a path, and every sanitiser has an escape nobody thought of — a
  key of `..` with the obvious character mapping walks straight out of the cache directory. A
  hex digest cannot express a path at all, is fixed-width, and shards evenly for free.
- **Eviction: LRU by mtime, no index table.** On every cache hit the file's mtime is
  bumped (one `utimes` call — atime is untrustworthy under `relatime`); a lazy sweep on
  the write path deletes oldest-mtime files when the cap is exceeded. The cache is fully
  disposable: deleting the directory costs re-fetches, nothing else.
- **Load on Google, and the politeness interaction (§9):** thumbnails get their own token
  bucket (default 8 req/s, burst 16), separate from the 2 req/s sync bucket. Justification: this traffic only exists while a human is scrolling a grid,
  and the real Google Photos web app fires dozens of thumbnail requests per scroll — an
  authenticated session fetching thumbnails at human pace is the most normal-looking
  traffic in this entire system. A cold 500-item album fills in about a minute; cached
  albums cost Google nothing. What it deliberately does not do: pre-fetch thumbnails for
  unbrowsed albums during sync runs — that would multiply automated request volume for
  speculative benefit.
  *Amended 2026-12-24 (§23):* "only while a human is scrolling" now holds for thumbnails and no
  longer for every picture gpb asks Google for. Once search, faces or descriptions are on, gpb asks
  for what it cannot decode itself with nobody watching. That traffic is kept small instead: one
  bucket at one request a second for the sweep and the writer of descriptions together, none while
  a backup runs, and none for the rest of a round once Google has said that asking is pointless. A
  library's HEICs and videos are normally asked for once each by the sweep and once more for their
  descriptions, which are written on a walk of their own: again when search and faces look at them
  at different times, when one of the three starts over (another search model, face data deleted,
  another model or language for the descriptions, the descriptions deleted), when one that could
  not be opened is retried a week later, and when a cover is cut from one.

## 11a. Where a photo was taken (added 2026-09-14)

*Built.* Google's listing says nothing about place — key, thumbnail, size, capture time, video
flag, and that is all — so a search by place has two possible sources: Google's own search
endpoint, driven the way the listings are, or the files in the pool, which carry their GPS tags
untouched (§8). The pool was chosen. It is independent of Google, it covers files Google has
since dropped, and it needs no further protocol discovery; what it misses is any photo without
a GPS tag, and any place Google inferred rather than read. **Measured 2026-09-14 on the
deployed pool** (a sample of 400 per type, counts only): 99% of HEICs carry a place, 59% of
JPEGs (2008: none; 2013: a fifth; 2017 on: most), 41% of MP4s, none of the PNGs, GIFs and
WebPs. Nothing was unreadable.

`internal/geo` reads the coordinates out of a file's own structure, stdlib only: a JPEG's APP1
segment, a TIFF or DNG's IFDs, the Exif item a HEIC names in its `iinf` and locates with its
`iloc`, the ISO 6709 string a movie keeps as `©xyz` under `udta` or under the QuickTime keys,
the `EXIF` chunk of a WebP, the `eXIf` chunk of a PNG. It reads headers and seeks past bodies,
because a movie's index sits behind its frames. A location of 0°,0° is read as none: that is
what a phone with its GPS off writes. A file that carries nothing usable is recorded as read
with no place, which is a different fact from a file nobody has read yet (`located_at`).

Every backed-up file is read once. A new download is read as it lands, while it is still in
the page cache. The library that was already there is read by a sweep the daemon runs from
its start, one file at a time on one goroutine, in batches of 500 between commits, because the
reading is disk-bound — on the box's cold disk around a tenth of a second a file, so the first
sweep over 96,000 files takes hours — and it shares the disk with the nightly run. Until it
has finished, the Photos page says how far it has got, because a search over part of the
library looks exactly like a search that does not work.

A name typed into the Photos page is turned into a box on the map by one query to a Nominatim
server, OpenStreetMap's public one by default (`[places] lookup_url`). It is the one server
that is not Google which this program talks to without having been given its address (the three of
§23 get nothing until they are), and what it is sent is the name that was typed and
nothing else — no coordinate, no photo, no account; the public server's policy of one request a
second and an identifying agent is kept. The answer is remembered in the `places` table, found
or not, so a name is asked once. An empty URL turns the search off and the page offers none.
The grid, its timeline and the viewer are then all narrowed by the same box: the timeline's
windows are fetched from `/photos/cells?place=…`, which reads the remembered box and asks nobody.

The first match is taken and its full name shown, so a wrong first match is visible rather
than a mystery. Choosing among several, a search on album pages, and a box that crosses the
antimeridian were left out.

## 12. Configuration

One file, `/data/config.toml` (BurntSushi/toml), created with defaults on first run.
Everything has a default except the web password; a fresh install needs `gpb passwd` and
nothing else.

```toml
photos_dir = "/photos"

[web]
listen           = ":8080"
external_url     = "http://<host>:8090"   # used in notification links and in the certificate
password_hash    = ""       # argon2id PHC string; written by `gpb passwd`
session_idle_ttl = "720h"   # 30 days

[web.tls]
mode      = "off"   # off | self-signed | provided; §15
cert_file = ""      # paths inside the container, for mode = "provided"
key_file  = ""

[schedule]
sync_at            = "03:30"   # daily, local time; re-read before every check
keepalive_interval = "12h"
warmup_retries     = ["5m", "15m", "1h"]   # after a warmup that could not be made; [] = wait for the keepalive

[browser]
start_timeout   = "1m"    # Chrome printing its DevTools address; chromedp's own is 20s
connect_timeout = "30s"   # then answering on it; chromedp's own is 10s
warmup_timeout  = "2m"    # one whole attempt, page load included

[limits]
download_workers    = 3
requests_per_second = 2.0
min_free_bytes      = 8589934592   # 8 GiB; a run stops rather than eat into it, 0 for no floor

[thumbs]
cache_max_bytes     = 1073741824   # 1 GiB
requests_per_second = 8.0

[places]
lookup_url = "https://nominatim.openstreetmap.org/search"   # a name → a box on the map; empty = no search

[search]
url     = ""                  # an OpenAI-style embeddings server that takes pictures; empty = off (§23)
model   = "embeddinggemma-2"  # another model means looking at the whole library again
api_key = ""                  # sent as a bearer token, and kept here in the clear like the MQTT one

[faces]
url   = ""                    # Immich's machine-learning server; empty = off. It has no password
model = "buffalo_l"           # faces stored from one model cannot be compared with another's

[descriptions]
url      = ""                 # a chat server with a model that sees pictures; empty = off (§23)
model    = "mistral-5-nano"   # another model or language means describing the whole library again
api_key  = ""                 # sent as a bearer token; a new address on the settings page drops it
language = "English"          # free text, such as "English and German"
from     = "23:00"            # local time; from and until both empty = at any time
until    = "07:00"            # may be past midnight
wake     = true               # may wake a server that sleeps

[notify]
command = ""   # e.g. "/data/hooks/notify.sh"; argv: <event> <message>

[mqtt]
broker           = ""              # e.g. "<host>" or "tcp://mosquitto:1883"; empty = off
username         = ""
password         = ""
topic_prefix     = "gpb"           # state, availability and command topics live under this
discovery_prefix = "homeassistant" # where Home Assistant listens for entity announcements
```

Env overrides exist only where the container, or a machine that is not the container, needs
them: `GPB_DATA_DIR` and `GPB_PHOTOS_DIR` for where the two mounts land, `TZ` for the clock
the schedule reads, `GPB_CHROME_PATH` for a browser that is not on `PATH` as `chromium` —
which is every macOS development box — and `GPB_NOVNC_DIR` for a noVNC that is not at the
Debian package's path. No flags-vs-file layering beyond that.

One further variable is read and is not really an override: **`container`**. Podman sets it
itself, the compose file sets it explicitly because Docker sets nothing, and it is the only
signal the process has that something else owns its lifecycle — which is what the Restart button
(§10) needs to know before it offers to stop the daemon.

Which settings are re-read as they are used and which wait for a restart is not a detail: the
settings page states it per field, because a page that silently accepts a change nothing acts on
is worse than one that refuses it. Re-read live: the backup time, the broker settings, the
password. Read at startup: the keepalive interval, the limits, the thumbnail cache, the notify
hook, the search, face and description services, and encryption — which is the one people meet,
since its whole effect is that the page moves to another address.

## 13. Deployment: the image, the Quadlet unit, and Compose

- **Image:** multi-stage. Stage 1: `golang` builds the static `gpb` (CGO disabled —
  possible because of the modernc driver). Stage 2: `debian:bookworm-slim` +
  `fonts-liberation fonts-noto-color-emoji xvfb x11vnc novnc websockify tini`, and Chrome's
  shared libraries. Chrome is Google's own `.deb`, not Debian's `chromium` package — see §6, where
  that distinction is the difference between a session that lives and one that dies in two
  minutes. Headful and `--headless=new` come from the one package either way.
  Target is `linux/amd64` only — Google ships Chrome for Linux on that architecture and no other,
  so this is now the browser's constraint rather than the server's. Runs as a non-root user, `tini`
  as PID 1, `deploy/entrypoint.sh` then `gpb daemon`.

  **Chrome is not in the image.** 0.1.0 said no image should ever be published, because one
  carrying Chrome would be redistributing software that is not free and not ours to hand on — and
  that left every reader building their own. 0.1.1 publishes
  [`sodre90/gpb`](https://hub.docker.com/r/sodre90/gpb) instead, and the container downloads
  Chrome from Google's own server into `/data/chrome` the first time it starts: what is
  redistributed is this project, and Chrome reaches the reader from Google under the terms they
  accept there, exactly as it would installing it on a laptop. It lands on the volume rather than
  in the container so a new image does not fetch it again — 110 MB down, ~430 MB unpacked, once.
  The image is smaller for it, 688 MB against 1.3 GB.

  The dependency list is the part that could rot: an image without Chrome still needs every
  library Chrome links against, and a list copied into the Dockerfile would be right until the
  release that added one. A throwaway build stage downloads the `.deb`, reads `dpkg-deb -f … Depends`
  and passes those package names on; nothing else of that stage reaches the image. Measured on the
  box 2026-08-13: the extracted Chrome starts **sandboxed** — no `--no-sandbox` fallback in the
  journal — and renders `accounts.google.com` in 2.2 s. A cold, never-signed-in profile times out
  its first warmup either way, on this image and on the Chrome-carrying one alike; that is the
  fresh-install path, not a regression.
- **Chrome sandbox note:** Chrome's own sandbox wants unprivileged user namespaces
  *inside* the container, which nested under rootless podman may not be available. If the
  browser fails to start, the accepted fallback is `--no-sandbox` — tolerable here because
  this browser only ever visits Google properties, but it should be a fallback, not the
  default. Verify on the real box in Phase 1.

  **Phase 1 result (Docker, with Debian's `chromium`):** the sandbox was unavailable in the
  built image — Chromium reported *"No usable sandbox! If this is a Debian system, please
  install the chromium-sandbox package"* — and the automatic retry with `--no-sandbox` then
  started and navigated successfully. So the fallback was the expected path, not the exception.

  **Superseded 2026-08-10, once the image moved to Google Chrome:** the fallback has not fired
  since. Chrome's `.deb` installs its own setuid `chrome_sandbox`, which needs no user
  namespace, so the browser starts sandboxed under rootless Podman on the Fedora box. Measured
  across the warmups from 22:12 onward that evening; the 17:16 and 19:24 fallbacks in the
  journal are all from the Chromium image. The retry stays in the code — it costs one failed
  start on a host that needs it — and `Manager.Status().UsingNoSandbox` still reports which path
  a given deployment took, which is now the honest way to answer this rather than assuming.
  A page load that Chrome itself reports as failed on the network does not trigger it; a warmup
  that runs out of time still does.
- **Quadlet unit**, at `~/.config/containers/systemd/gpb.container` for the deploying
  user:

  The unit itself is checked in at `deploy/gpb.container` and is the copy to read; it is not
  reproduced here, because a second copy in prose is one that quietly stops being true. What
  belongs here is why it says what it says, which is the rest of this section. The parts worth
  knowing without opening it: the pool is a bind mount the deployer points at whatever disk has
  room, since a library this size outgrows a system disk and filling that one takes the whole box
  down; and the UI is published on **8090** because 8080 is the port everything else on a home
  server wants too — the container still listens on 8080 inside.

  **Since the release it is a template rather than one box's unit** (`%h` for the home directory,
  the pool defaulting beside the data, `TZ` and the publish address called out as settings). The
  guide says to diff before copying it over an install that already runs, because the failure it
  would otherwise cause — a pool quietly moving back under the home directory — is silent until
  the disk fills.

  Activate with `systemctl --user daemon-reload && systemctl --user start gpb`. Quadlet
  generates the real service unit; when a typo in the `.container` file yields a baffling
  "unit not found", inspect the generator output at
  `/run/user/$UID/systemd/generator/gpb.service`.
- **`Restart=always`, not `on-failure`.** The Restart button on the settings page (§10) stops the
  daemon *cleanly* and leaves starting it again to whatever runs it, and `on-failure` takes a
  clean exit at its word. The unit was deployed with this before the button existed, so the
  button could never appear on a daemon nothing would bring back. Proved on the box the same way
  a user would meet it: `podman kill --signal TERM`, then `NRestarts=1` and the UI answering
  again about fifteen seconds later.
- **Compose, for people who do not run systemd.** `docker-compose.yml` at the repository root is
  the second supported way in, and the two guides are separate — `deploy/compose.md` and
  `deploy/quadlet.md` — because following half of each is worse than following either. It builds
  rather than pulls, for the same Chrome reason as everything else; it declares
  `restart: unless-stopped`, which is Docker's spelling of the bullet above; and it sets
  `container=docker` itself, because Docker — unlike Podman — tells the process nothing about
  being supervised, and without it the settings page would hide the Restart button from every
  Docker install. Verified end to end on the box under docker-compose v5.3.1 on a scratch port
  and data dir: built, came up, answered the login redirect, and wrote its config 0600 and its
  profile 0700 as uid 1000. Rootless Podman driving that same file needs `userns_mode: keep-id`
  or the bind mounts land owned by a subordinate uid — which is exactly what the Quadlet unit's
  `UserNS=keep-id` is for, so that guide is the better answer on a Podman box.
- **Boot without login:** rootless user units start at login and die at logout unless
  lingering is enabled — `loginctl enable-linger <user>` is mandatory for an appliance.
- **SELinux is enforcing on Fedora by default.** Without the `:Z` volume suffix the
  container gets `EACCES` on the bind mounts and the failure mode (avc denials in the
  audit log) is obscure. `:Z` applies a private per-container category label — correct
  while gpb is the mounts' only consumer. If the photo pool is later also exported by
  Samba or another container, switch to `:z` (shared label) deliberately rather than
  fighting denials ad hoc.
- **`/dev/shm`:** Chrome uses shared memory heavily and the container default of 64 MB
  causes renderer crashes; `ShmSize=1g`.
- **`UserNS=keep-id`:** without it, files created by the container's UID land on the host
  owned by a subordinate UID (e.g. 100999) — obnoxious for a photo pool the user will
  browse and back up with host tools. `keep-id` maps the container user to the deploying
  host account, so the pool stays owned by the login user.
- **Networking and firewalld:** rootless podman (pasta) publishes the port without privileges,
  and a host address in front of the mapping — `PublishPort=192.168.1.10:8090:8080` — keeps the
  listener off every other interface. The shipped unit leaves that off, because a template cannot
  know the reader's address and an unreachable UI is a worse first run than a broad one; the
  guide says how to pin it.
  Fedora's firewalld blocks unsolicited inbound by default, so the port must be opened
  explicitly — `firewall-cmd --permanent --add-port=8090/tcp && firewall-cmd --reload` in
  the active zone (check with `firewall-cmd --get-default-zone`; `FedoraServer` on Server
  edition). This is the system's single deliberate network exposure.
- **Logging:** podman's default journald driver; `journalctl --user -u gpb.service`. The
  app logs plain lines to stdout and nothing else.
- **Updates vs the persisted profile:** an image rebuild plus restart never touches
  `/data` — the Chrome profile and the DB live on the volume and survive. With
  `AutoUpdate=local` and `podman-auto-update.timer` enabled, retagging a rebuilt local
  image restarts the unit automatically; equally fine is a manual `podman build` +
  `systemctl --user restart gpb`. A Chrome version bump changes the User-Agent, which is
  harmless because the HTTP client reads the UA from the running browser at each warmup
  (§5). Health status is a *signal*, not a trigger: `HealthOnFailure` is deliberately not
  set to kill/restart, because the most likely unhealthy state is `AUTH_REQUIRED`, which a
  restart cannot fix and would just churn. The health command is `gpb status --healthcheck`,
  which asks the *running daemon* over HTTP rather than opening the profile itself — two Chromes
  on one user data directory clash. That made it the one thing encryption broke: dialling `http`
  at a daemon now answering `https` returned 400 and reported a perfectly well daemon as dead,
  minutes after the setting was turned on. It now follows `web.tls` and pins to the certificate
  the config names, which is a *stronger* check than a trust store — the certificate is in none —
  reading the expected name off the certificate itself, since it dials 127.0.0.1 while a provided
  certificate is issued for the name people browse to.
- **Scheduling stays in-process, in the daemon.** A ticker asks, on each tick, whether the
  last window at `sync_at` has gone by unserved; keepalives interleave on their own
  interval. Each day's launch is shifted by a deterministic per-day offset within `[0, 15m)`
  after `sync_at` (derived from the data directory, password hash, and calendar date so restarts
  never double-run a day), alongside up to +50% random jitter on `video_pause` and up to half an
  interval of random spread on the shared request waiter — avoiding exact clockwork periodicity
  against Google while staying simple to read in run logs. The time
  is re-read from `config.toml` before every check, and `[limits]` before every pass, so edits
  on the settings page apply without a restart. Rationale over a
  systemd timer: the scheduler shares state with keepalive, `AUTH_REQUIRED` suppression,
  and the run guard — that is application logic, and ~40 lines of stdlib beats
  coordinating an external timer with a long-lived container. `gpb sync` remains available
  for anyone preferring external scheduling. A missed window (container down) is simply
  run at next startup if the last success is older than one interval.
- Manual operations go through `podman exec -it systemd-gpb gpb passwd|status|sync|version`
  (`docker compose exec gpb gpb …` on the other path).

## 14. Failure modes

| Failure | Detection | Response | Human-visible via |
|---|---|---|---|
| Cookies stale mid-run | Redirect to accounts.google.com / 401 / login HTML | One warmup + single retry, else abort run | `sync_runs.outcome`, notify on abort |
| Session dead (re-auth needed) | Warmup cannot reach logged-in photos.google.com | `AUTH_REQUIRED`: suspend syncs, keep gentle keepalive probing | notify `auth_required` with `/reauth` link, unhealthy healthcheck, `status`, banner on every web page |
| Warmup could not be made | Browser will not start, no network, timeout — anything that is not Google saying no | `WARMUP_FAILED`: keep the session and the last verdict, retry after 5 min, 15 min and 1 h (`schedule.warmup_retries`), then on the keepalive interval; never ask for a sign-in the user cannot usefully give | notify `warmup_failed`, warn banner on every web page, `session_problem` in Home Assistant |
| Login rejected as automated | `signin/rejected` URL during login | Surface clearly on the `/reauth` page; retry via desktop-run-container fallback (§6) | `/reauth` page |
| Protocol drift | Strict decoders → `ErrProtocolDrift`, naming the position and a scrubbed skeleton of the payload | One album: skip it, finish `partial`, name it on the run. No album decoded: abort the run as `drift` | `sync_runs.outcome`, the run's detail line on `/runs`, and after a `drift` a warn banner on every page |
| Followed album gone from Google | Its `last_seen_at` predates the refresh at the top of the run | Do not walk it, finish `partial`, name it and say to unfollow it. Album listing named nothing at all: abort the run instead | `sync_runs.outcome`, the run's detail line on `/runs` |
| Partial/corrupt download | Length mismatch, hash recorded at write; `verify` re-hashes later | Delete `.part`, retry with backoff, `failed` after N attempts | run summary, `!` badge in grid |
| Disk full | Preflight free-space check (require estimated run size + margin); `ENOSPC` mid-write | Abort before starting, or abort run cleanly; `.part` removed | notify `disk_full` |
| Chrome won't start / zombie | chromedp context error / warmup timeout | Kill process tree, retry once, else treat as failed warmup | notify on repeat |
| Killed mid-run | Stale `.part` files, `downloading` rows, stale lock | Startup reconciliation requeues; `flock` dies with the process | `status`, `/runs` |
| Web login brute force | Failure counter | Fixed per-attempt delay, then lockout (§15) | notify `web_lockout` |
| Re-auth flow left open | Idle timer on the noVNC stack | Automatic teardown after 15 min idle (§15) | notify `reauth_closed` |
| DB corruption | SQLite error on open/integrity_check at daemon start | Daemon refuses to run; weekly `VACUUM INTO /data/state.backup.db` limits blast radius | notify, unhealthy |

*Built.* The last two rows leaned on things 0.1.0 shipped without, and both are there now.

`gpb verify` re-reads every file the store calls done and compares it with the hash taken while it
was written. It is the only thing that reads a finished file again: a run notices a file that has
*gone* — `reclaimVanishedFiles` does that at the start of every pass — but a file quietly rotted by
a failing disk keeps its name, its size and its place in the pool, and nothing else would ever
look. It reads every downloaded file rather than only the ones still in the sync set, because a
photograph backed up before its album was unfollowed is still a file this backup put on the disk.
`--repair` puts the damaged ones back on the work list, where the next run fetches them and renames
the good copy over the bad one; nothing is deleted, since a corrupt file is still the only copy of
that photograph until its replacement has landed. An *unreadable* file — a permissions error, a
volume that came up late — is reported and never requeued: re-downloading a library on the strength
of a bad mount is a worse outcome than the fault. The command exits non-zero when it found
anything, so a monthly cron entry needs no output parsing to notice.

*The daemon runs it monthly itself (added 2026-09-22),* because the container has no cron and
the advice above assumed the reader would build one. Same shape as the database copy below: an
hourly tick asks the age of `/data/verify.last`, written only when a sweep finishes and holding
its one-line report. It never repairs — whether the fault is the files or the mount is a call for
the person the `verify_problems` notification reaches — and it never starts while a backup runs,
since the two would share a disk and one of them is hours of reading. The reverse is allowed: a
backup that falls due mid-sweep starts anyway and shares the disk, because the backup is the job
and the sweep is only a check on it. The first question is asked
an hour after startup, not at it, so a fresh install or an upgrade does not begin by reading the
whole pool alongside its first warmup.

`gpb duplicates` (added 2026-09-14) is the one command that deletes, and the rule under which it
does is deliberately the same one the review queue uses (`sameBytesCopy` and `sameNameCopy`,
two constants in the store, each with an index of its own since 0016): a written-off item is a *copy* when a `done` item holds the same sha256, or the same
filename and capture second at a size at least as large. Google's listing carries a photo under
a second key for days or weeks and then drops it — 145 of the first 300 write-offs in a library
of 96,000 were such copies, 85 byte for byte and 60 as a smaller re-encode; 164 and 1.0 GB by
the time the command was written — and each left a file in the pool that no link points at and
a cell in the Photos grid with a thumbnail Google no longer serves. The command lists the pairs by
default and acts only with `--delete`, and before it unlinks anything it re-reads the copy that
stays and compares it with its recorded hash: a copy that cannot be read or hashes to something
else keeps its twin, since the twin may then be the only good copy. The twin's row goes with
the file — `Forget`, the only `DELETE` on `media_items`, in one transaction with the album
memberships and the selection that point at it — because a row with no file would sit in the
Photos grid for ever as that grey cell; removing the twins is what makes the cells go. Each pair is
verify → unlink → forget
on its own, so a crash leaves at most one file gone with its row still present, and the next pass
finishes it. The daemon does not run this on a schedule: deleting is a thing a person asks for.

The weekly database copy is the daemon's own, an hourly tick that asks the age of
`/data/state.backup.db` rather than a timer this process holds — the same reasoning as the backup
schedule in §13, and it matters more here: this daemon is restarted with every image rebuild, and a
week counted in memory would be reset each time and never fall due. `VACUUM INTO` rather than a
file copy, because the live database is in WAL mode and a copy taken mid-run would be a torn one.
It writes `state.backup.db.part` and renames, so last week's copy is never removed before this
week's is known to have worked. A failure logs and fires the notify hook: a backup that fails
silently is not a backup.

*A copy is also taken when something has been erased (added 2026-12-24),* whatever the age of the
last one, because that one still holds it: what search, faces and descriptions stored about a photo
moved to the vault or removed by `gpb duplicates`, and everything "Delete all face data" or "Delete
all descriptions" removed (§23). The database counts erasures, and how many of them the copy is known to be without, so an erasure made
by the command line, or one the daemon was stopped in the middle of copying after, is still owed at
the next hourly tick. Inside the daemon it does not wait for the tick: it copies once nothing more
has been erased for 30 seconds, so that moving a whole album makes one copy and not hundreds.

Notifications are one mechanism: exec `notify.command` with `<event> <message>`. The user
already runs a Telegram notifier; a two-line hook script plugs into it. No built-in
Telegram/SMTP/webhook clients — the hook is the extension point and it is enough.
Messages that call for action carry the relevant `external_url` link so they are tappable
on the phone.

## 15. Security

The inherited stance, still true:

- The profile directory is a **full Google account credential** — not scoped to Photos.
  Anyone who can read `/data/profile` can read the user's Gmail. This is inherent to the
  approach and must be understood.
- Containment, not theatre: `/data` mode 0700, container runs non-root, cookies and tokens
  never logged (the `Session` type has no `String`/`MarshalJSON` exposing values), and drift
  reports carrying the arity and types of a payload but never a value from inside it — no
  payload is written to disk at all, so there is no second copy of the library to protect.
- At-rest encryption of the profile inside the same always-on box is deliberately **not**
  attempted: the daemon would need the key on the same disk to run unattended, so it adds
  a step, not a barrier. If at-rest protection matters, encrypt the volume itself.
- `--password-store=basic` stores cookies with a fixed obfuscation key — that is exactly
  what makes the profile portable and exactly why filesystem permissions are the real
  boundary. Stated so nobody mistakes it for encryption.

What is new: there is now an HTTP surface on the LAN fronting a live Google session and
able to trigger downloads. Threat model: the attacker is anything on the LAN — a guest
device, a compromised IoT gadget, a laptop with malware. The prize, in ascending order:
browsing the photo metadata, triggering syncs, and — the crown jewel — the re-auth page,
which is an interactive, fully authenticated Google browser.

### Password: argon2id

`golang.org/x/crypto/argon2`, `argon2.IDKey` with time=3, memory=64 MiB, threads=1,
32-byte key; per-hash random salt; stored as a PHC-format string in `config.toml`, written
by `gpb passwd`. Why argon2id over bcrypt: memory-hardness (GPU/ASIC resistance), no
72-byte input truncation, and it is the current recommendation for new systems. The
honest trade-off: bcrypt's `GenerateFromPassword`/`CompareHashAndPassword` are
harder to misuse, while `x/crypto/argon2` ships only the KDF, so we owe a ~30-line PHC
encode/verify helper — acceptable, and the parameters travel inside the stored string.
Verification cost (tens of ms, 64 MiB) is irrelevant at one login per weeks.

### Sessions

- 32 random bytes from `crypto/rand`, base64url, kept in the `web_sessions` table. Only a
  SHA-256 of the value is stored: the row is a bearer token, and a hash of one cannot be
  presented. No salt and no stretching — the input is 32 random bytes, so there is nothing
  to guess at.
- **They used to live in a map, and a restart logged the one user out.** That was recorded
  here as a feature-sized cost and turned out not to be: an appliance is redeployed often
  enough that being dropped on the login page mid-task became the ordinary experience of
  updating it. Reversed 2026-08-13.
- Cookie flags: `HttpOnly`; `SameSite=Lax`; `Path=/`. **Lax, not Strict, deliberately:**
  the `auth_required` notification link tapped in Telegram is a cross-site top-level GET
  navigation, which Strict would strip the cookie from — bouncing an already-logged-in
  user to the login page at exactly the moment we want re-auth to be one tap. Lax still
  withholds the cookie on cross-site POSTs. **`Secure` follows `web.tls`**: set when encryption
  is on, and not before — a `Secure` cookie on a plain-HTTP install is one the browser never
  sends back, which is a locked-out user rather than a safer one.
- **One cookie name per scheme:** `__Host-gpb_session` over https, `gpb_http_session` over
  http. A browser will not let a plain-HTTP page replace a `Secure` cookie of the same name,
  so while both used `gpb_session`, turning encryption off locked out every browser that had
  signed in over https: the right password was accepted, the new cookie thrown away, and the
  next page was the login page again — for as long as the old cookie's 30 days ran. The
  `__Host-` prefix also has the browser accept the https cookie only from this host, for the
  whole site. Changed 2026-10-07.
- Expiry: 30-day idle TTL (sliding), 90-day absolute. Token rotated on every successful
  login; logout deletes server-side.

### CSRF

Two stdlib-cheap layers: `SameSite=Lax` on the cookie, plus Go 1.25's
`http.CrossOriginProtection` wrapped around the mux, which rejects non-safe-method
requests whose `Sec-Fetch-Site`/`Origin` headers indicate another origin. Honest caveat:
browsers only send `Sec-Fetch-Site` to "trustworthy origins" (HTTPS or localhost), so on
plain LAN HTTP the protection rests on the `Origin`-header fallback (browsers do send
`Origin` on cross-origin POSTs regardless of scheme) plus SameSite. No token machinery,
no hidden form fields — and all mutating endpoints are POST, never GET. Turning encryption on
(below) retires that caveat rather than working around it: the origin becomes trustworthy by the
browser's own definition and `Sec-Fetch-Site` starts arriving. A second reason it is worth
turning on, and one nobody would think to look for.

**Build requires the toolchain `go.mod` asks for — currently Go 1.26.12 — and never one below
1.25.1.** Go 1.25.0 shipped `CrossOriginProtection` with a bypass-pattern flaw
(CVE-2025-47910) that let some cross-origin POSTs through; 1.25.1 tightened it to exact
matches. The version lives in `go.mod`, with the builder image pinned to the same patch
release, so a stale base image cannot silently reintroduce it.

The floor moves whenever `govulncheck` finds a standard-library fix that gpb's own code reaches.
It was raised from 1.26.4 to 1.26.6 on 2026-09-22 for eight of them, among them an `os.Root`
escape through a symlink and a trailing slash, in a call that `openInPool` reaches. It was
raised again to 1.26.10 on 2026-11-03 for fourteen, eight of them in `net/http` and one a
`crypto/x509` distrust of compromised intermediate certificates that only 1.26.10 carries.
It went to 1.26.12 on 2026-12-22 for the `net/http` security fixes in 1.26.11 and 1.26.12 and
the `mime` one in 1.26.12. gpb serves its pages and talks to Google over `net/http`, and parses
Google's `Content-Disposition` header with `mime`. Whether its own code reaches those exact
fixes was not measured, because `govulncheck` was not run for that change. Since then CI runs
`govulncheck` on every pull request and every push to main, so a reachable standard-library
vulnerability, the next reason to raise the floor, shows up as a failed check.

### Login rate limiting

A fixed 1-second delay on every attempt, and after 10 consecutive failures a 15-minute
lockout. Both are **global, not per-IP** — on a LAN, source addresses are trivially
spoofable and there is exactly one legitimate user, so per-IP accounting adds bypasses,
not protection. A lockout fires the notify hook (`web_lockout`): someone is poking the
box, and the user should know.

### The services that look at the pictures (added 2026-12-24)

Search, faces and descriptions (§23) add something this program did not have before: pictures
leaving it for somewhere other than the disk and the browser. What follows from that:

- **It happens only towards an address the owner typed.** All three are off with an empty address,
  and no client of theirs follows a redirect, so an answer from a service cannot send the next
  picture somewhere else.
- **The face service has no authentication of any kind.** Anyone who can reach it can use it, so it
  belongs on a container network that only gpb is on, with no published port; the deploy guides set
  it up that way. The same network is where the search service goes. Over plain HTTP the pictures
  cross it in the clear, which is acceptable on a network inside one machine and not across a LAN.
  A description server may well be another machine: over plain HTTP the pictures and its key then
  cross that network for anything on it to read.
- **A key stays with its address.** Saving another address for the description service on the
  settings page forgets the stored key, unless a new one is typed with it: otherwise whoever can
  change the address could have the key sent to a machine of their own.
- **Names and faces are now on the disk.** `state.db`, and its copy, hold the names the owner gave,
  a vector for every face and a small picture of each person's face. They sit behind the same 0700
  directory as the profile, and the pages and the API that show them behind the same password. So
  do the descriptions, which may quote whatever was legible in a picture: a sign, a letter, a
  screen.
- **Nothing about them is logged:** no picture, phrase, description, name or key, and no address
  with its credentials. An error from a service is kept as its status and not as what it said,
  since a server may echo back what it was sent.

### Bind address, firewalld

The Quadlet can publish on one host address only — the deployment it was written for did, and
the shipped template does not, because it cannot know the address (§13) — and firewalld requires
the single explicit port opening. Nothing else listens; websockify and any debug surface bind to
`127.0.0.1` inside the container.

### TLS, honestly

The password and the session cookie cross the wire in the clear under plain HTTP; no
amount of hashing at rest changes that. Options weighed:

- **Plain HTTP** — an on-path LAN attacker (rogue Wi-Fi client, ARP spoofing) captures
  the password and cookie, which yields the whole web UI *including the ability to open
  the re-auth page* (its password re-confirmation, §below, is the same sniffable
  password). LAN compromise means Google-session compromise.
- **Self-signed certificate** — encrypts the wire, but browsers scream on every device,
  and unless the cert is installed on each client it mostly trains warning-clicking; it
  authenticates nothing to a user who bypasses the warning.
- **Reverse proxy + ACME** — needs a public domain and DNS plumbing; over-engineering for
  one user on one LAN.

The recommendation here was **plain HTTP for v1**, on the stated assumption that the home LAN is
trusted, with Tailscale as the upgrade path and self-signed certificates dismissed as
warning-training.

**Built anyway, 2026-08-13, and the dismissal was half wrong.** What the argument above gets
right is that a self-signed certificate authenticates nothing; what it skips is that the
alternative was not authenticating nothing — it was *encrypting nothing*, against a threat model
(§15 opening) whose whole content is somebody on the wire. Against a passive listener on the LAN
the certificate is the entire difference, and against an active attacker it is no worse than what
it replaced. The usability objection is also smaller than it reads: this is one appliance that
one household reaches from a handful of devices, and the warning is accepted once per device
rather than per visit.

So `web.tls.mode` is `off | self-signed | provided`:

- **Off is still the default**, and that is deliberate rather than timid. An appliance has to
  answer *somewhere* before it can be configured at all, and an upgrade that moved a running
  install to an address the owner never chose would be a worse failure than the one it prevents.
- **Self-signed** writes a certificate into `/data/tls/` at the next start, key 0600, valid 397
  days — Safari refuses longer, and somebody tired of clicking through the warning will put this
  in a trust store, where that rule applies to a certificate made here exactly as to one from a
  public CA — and renewed a month before expiry at a restart. The names come from `external_url`,
  because inside a container the process cannot learn the address people browse to: its hostname
  is a random hex string and its own IP is on a network nobody browses from.
- **Provided** takes paths inside the container and is *loaded when you save*, not at the next
  start: a daemon that will not listen is a daemon whose settings page cannot be reached to
  correct the typo that stopped it.

Three consequences that only showed up once it existed:

- **The address has to move with the scheme.** `external_url` is what the sign-in links are built
  from, and one left saying `http` leads nowhere. The save that changes encryption rewrites the
  scheme and says so; no other save touches it, so anyone terminating TLS in a proxy in front of
  this is not fought. An address whose scheme is neither `http` nor `https` is left alone — a bare
  `host:8090` parses with the host in the scheme's place, and "fixing" that would eat the host.
- **The container's health command had to follow** (§13), or turning encryption on turns the
  container unhealthy.
- **Encryption is read once at startup**, which is what finally made a Restart button (§10) worth
  building: it is the only setting whose whole effect is that the page moves elsewhere, so
  "restart the way you started it" was advice nobody could act on from a phone.

Tailscale remains the better answer for reaching this from outside the house, and is untouched by
any of the above.

### The re-auth page — the highest-value target in the system

`/reauth` exposes, while active, a headful browser holding a fully authenticated Google
account. Its exposure is designed, not incidental:

- **Off by default.** Xvfb, headful Chrome, x11vnc, and websockify are not running.
  They are spawned only when an authenticated user clicks "Start browser login", and that
  action requires **re-entering the web password** — a stolen idle session cookie alone
  cannot open the flow.
- **Never directly reachable.** websockify binds to `127.0.0.1` inside the container; the
  only path in is the app's `/reauth/ws` proxy, which accepts only the session that started
  the flow — or, once that session no longer exists, the next one to ask. Ownership that
  outlives its owner is how a signed-in Google window ends up running with nobody able to
  close it, so logging out stops the browser it started, and a browser orphaned another way
  (an idle session, an abandoned tab) is adopted rather than stranded until the idle timer.
- **Two display modes, one flow.** The Xvfb/VNC chain exists solely because the server has
  no screen. On a machine that has one — in practice a macOS development box — the stack
  degrades to launching the headful browser on the host's own display, and `/reauth/ws`
  returns 501 because there is no canvas to bridge. This is not a convenience branch: the
  macOS Chrome build is a Cocoa application with no X11 backend, so it *cannot* render
  into Xvfb regardless of what is installed. Everything else — the password
  re-confirmation, the profile lock, ownership, teardown, the verification warmup — is
  shared. The security posture differs in one way worth stating: in host-display mode the
  browser is visible to whoever is at the machine rather than to whoever holds the web
  session, and the idle timer has no VNC traffic to measure, so it becomes a fixed cap
  measured from when the flow opened.
- **Torn down eagerly**: on detected login success (the next warmup asserts a logged-in
  state), on an explicit "Done" click, or after 15 minutes without VNC activity —
  whichever comes first. Teardown kills the headful browser; the profile keeps the
  result.
- **Audited**: every start and stop of the flow is logged and fires the notify hook, so a
  re-auth the user didn't initiate is loud.
- Residual risk, stated plainly: while a flow is open, whoever controls that web session
  controls a live Google browser. The mitigations bound the window and the audience; they
  do not eliminate it.

## 16. Testing strategy

The core problem: the true counterparty is unstable and cannot be meaningfully mocked into
safety. The strategy is to make everything *around* the protocol rigorously testable, keep
the protocol surface thin, and detect real-world drift fast.

- **Fixture/golden tests (`gphotos` decoders):** recorded real batchexecute responses,
  scrubbed of identifiers, checked into the repo. Decoders are pure `[]byte → structs`
  functions; drift fixes start by re-recording a fixture, which doubles as documentation
  of what changed.
- **Engine tests (`syncer`):** `Lister`/`Downloader` implemented by in-memory fakes with
  fault injection — truncated bodies, 429s with `Retry-After`, mid-stream auth failure,
  ENOSPC via a small tmpfs. Assert plan correctness, resume, atomicity (kill between write
  and DB update), and the state machine.
- **HTTP-level tests:** the real client against `httptest.Server` replaying fixtures,
  including the stale-cookie redirect dance.
- **Web handler tests:** `net/http/httptest` against the real mux with fake store/syncer.
  Cover the session middleware (no cookie → redirect to `/login`, expired session, token
  rotation on login), login failures and the lockout counter, cross-origin POST rejection,
  the album mode and pick-batch endpoints (including select-all-in-album against a large
  fake album), and review-queue actions. A render test walks every template with fixture
  data so template errors fail in CI, not in front of the user.
- **Thumbnail tests:** cache hit and miss paths, singleflight collapse under 200
  concurrent requests for one key, LRU eviction under an artificially small cap, and
  upstream failure → placeholder without cache poisoning — all via `httptest` with a fake
  upstream.
- **Live contract tests:** `//go:build live`, run manually (never in CI) against the real
  account using a dedicated small test album; asserts listing shape and one download
  round-trip with hash comparison. This, plus the production canary, is the honest answer
  to "how do you test against an unstable third party": you don't simulate it — you probe
  it cheaply, continuously, and fail loudly.
- **Store tests:** real SQLite files in `t.TempDir()` — the modernc driver makes this free.

## 17. Go package layout

```
gpb/
  cmd/gpb/main.go          subcommand dispatch (stdlib flag; no CLI framework)
  internal/auth/           chromedp lifecycle, warmup, Session export, re-auth flow
  internal/gphotos/        batchexecute client, decoders, download, thumbnails; fixtures/
  internal/store/          sqlite open/migrations, queries, selection model
  internal/syncer/         planner, worker pool, limiter/backoff, file writes
  internal/engine/         assembling a run: warm the profile, harvest the session, wire it up
  internal/links/          the album symlink view of the pool (§8)
  internal/thumbs/         thumbnail cache, fetch orchestration, eviction
  internal/pictures/       a backed-up item as an upright picture, from its file or from Google
  internal/recognition/    search, faces and descriptions: the HTTP clients, the sweep, the grouping,
                           the writer of descriptions (§23)
  internal/geo/            where a file says it was taken: Exif GPS, HEIC items, movie strings
  internal/places/         a name to a box on the map, by way of a Nominatim server
  internal/web/            handlers, session/CSRF/rate-limit middleware, TLS, templates/,
                           static/ (embed.FS), noVNC proxy
  internal/daemon/         schedule loop, canary, health state, notify hook
  internal/homeassistant/  MQTT discovery, state publishing, command topics
  internal/config/         toml load/defaults, passwd hashing helper
  internal/version/        the release number, and nothing else
```

Three of those were not in the plan. `engine` came out of `daemon` and the CLI needing the same
five steps before a run; `links` out of §8 turning into more than a helper; `version` out of the
release, which needed one place for the number rather than a constant per caller.

Interfaces (`Lister`, `Downloader`, the thumbnail fetcher) are declared where they are
consumed, per Go convention. No `pkg/`, nothing exported: this is a program, not a
library.

## 18. Build plan (each phase ships something usable)

The web UI replacing the TUI reorders the plan: the auth flow now *lives inside* the web
UI, so a minimal web server moves up from the old "phase 3, UI last" position into
Phase 1 — it is the door to everything else.

- **Phase 0 — spike (days, throwaway code).** In a logged-in desktop browser: record
  batchexecute listing calls, replicate album list + album page in a scratch Go client
  with pasted cookies; capture the Shift+D download request and attempt it over plain
  HTTP, byte-comparing against the browser's file (EXIF/GPS intact, video untranscoded).
  Additionally capture one thumbnail URL from a listing and test it with and without
  cookies, noting expiry (§5, §11). **Gate:** decides pure-HTTP download vs
  browser-download fallback and settles the edited-photos and thumbnail-auth questions.
  Fixtures recorded here seed the test suite.
- **Phase 1 — auth core + web shell.** Warmup, session export, staleness detection,
  keepalive loop, `status`; the minimal web server: password login and sessions,
  `/reauth` with the embedded noVNC flow, a bare status page. Quadlet unit deployed on
  the real box. Deliverable: a container on the Fedora server that can hold a Google
  session for weeks, with re-auth one tap from the phone — and the Chrome-sandbox and
  login-from-server-IP questions answered on real hardware.
- **Phase 2 — headless sync MVP.** Store, `gphotos` listing + download, syncer with
  resume/verify, `gpb sync`. Deliverable: real unattended-capable backups of chosen
  albums — the project is already useful before it is pretty. *Done.* Selection turned
  out not to need hand-edited SQL: `gpb albums`/`follow`/`unfollow` were cheap enough to
  build alongside, so Phase 3's web picker replaces a working CLI rather than a stopgap.
- **Phase 3 — web curation.** Album list with sync modes, the thumbnail subsystem and
  item grid with picks, the review queue, runs/history page. Replaces hand-edited
  selection. *The album list, the album symlink view (§8), the thumbnail subsystem (§11) and
  the item grid with picks are built.* The symlink view turned out to belong here rather than
  in Phase 5: it is what makes the backup browsable in a file manager, and pruning it is how
  an unfollow becomes visible on disk. `sync_mode = picked` is now usable end to end.
  Remaining: the review queue and the runs/history page.
- **Phase 4 — daemon polish.** Scheduler, canary, notifications, healthcheck wiring,
  settings page, Quadlet/auto-update polish. Deliverable: the full always-on appliance. *Done,*
  and it collected the things that only a running appliance asks for: the Home Assistant bridge
  (§20), https (§15), the Restart button (§10), and sessions that survive a redeploy.
- **Phase 5 — niceties, on demand.** `verify` sweep, `[Library]`
  full-library mode if not already trivial, weekly DB backup. *Done.* `[Library]` shipped early
  with Phase 3; the `verify` sweep and the weekly `VACUUM INTO` (§14) are what 0.1.0 left open and
  landed straight after it. Neither is a nicety in the end — between them they are the only reason
  to believe the backup on the disk is still the backup that was made.
- **Phase 6 — the release, which was not in the plan.** Apache-2.0, a version constant and
  subcommand, a compose file beside the Quadlet unit, and the deployment guides rewritten for
  somebody who does not have this box: `<host>` and `%h` where one address and one home
  directory used to be, and every measured fact kept, because the measurements are the argument.
  What the README owed a stranger was different from what it owed its author — chiefly that
  Google neither offers nor supports this, that the profile is a whole Google account, and that
  an image carrying Chrome would be redistributing Chrome.
- **Phase 7 — an image to pull, 0.1.1.** The Chrome constraint had left the whole audience
  building their own; taking Chrome *out* of the image and letting the container fetch it from
  Google on first start (§13) removes the constraint rather than living with it. Published as
  `sodre90/gpb` and deployed straight onto the box it was written for, which is the only test that
  counts: the live install now runs the same artefact a stranger would pull.

## 19. Open Questions / Decisions Needed

Assumptions I made to keep moving are marked (A); genuine unknowns are marked (?).
*(Resolved and removed since the last revision: passkey-only login — the account uses
password + phone prompt; server architecture — x86_64; TUI-runs-on-NAS; photos volume on
a network filesystem — local disk.)*

1. **RESOLVED for stills — pure-HTTP download works.** Phase 0 fetched an original from
   `video-downloads.googleusercontent.com` with **no cookies**: HTTP 200, correct
   `Content-Disposition` filename, GPS coordinates and camera model intact at full
   resolution. The browser-driven `Downloader` fallback is not needed for photos.
   Video confirmed too: 522 MB `video/mp4`, untranscoded, no cookies. **Both of the old
   API's fidelity failures are absent from this path.**

   **Critical corollary — `=d` must never be used.** Item listings embed an `lh3` base URL
   whose `=d` suffix returns a plausible-looking JPEG with *no EXIF segment at all*, no
   GPS, and a 4K 16:9 re-encode instead of native resolution. It would produce backups
   that fail silently. §8's fidelity checks should assert an APP1/Exif marker on stored
   stills so this can never creep in.
   *Met differently (2026-09-22):* the downloader refuses every host but the two content hosts
   below, so an `lh3` URL cannot be fetched at all, and a test pins that refusal. The Exif
   assertion lives in the live contract test instead of the write path, because a stored still
   with no Exif is ordinary — screenshots, images saved from messengers, PNGs — and a check
   there would fail real photographs.

   **URL minting also resolved.** `VrseUb` with payload
   `[mediaKey, null, null, null, albumId]` returns a signed download URL at `[1]`. The
   full chain — `F2A0H` albums → `snAcKc` items → `VrseUb` URL → plain GET — is proven end
   to end over HTTP; only auth needs a browser, exactly as §3 assumed. The `Downloader`
   browser fallback can be dropped from Phase 2 scope (keep the interface; it costs
   nothing and is the natural seam if this drifts).

   Remaining sub-question: **how long a signed URL lives**, which matters for how long a sync
   run may hold a minted URL before fetching. Phase 2 sidesteps it by minting per fetch
   attempt rather than caching URLs across a run, so a resume gets a fresh URL instead of a
   mysterious 403. Measured on 2026-09-24 with `gpb probe --again-after 1h`: one URL on
   each host (`video-downloads` and `photos.fife`) still served the same bytes an hour after
   it was minted. That is a floor, not the lifetime; nothing yet needs the ceiling.

   **NEW, Phase 2 — `VrseUb` mints on two hosts, and both serve originals.** Measured live
   on 2026-08-10. The same call answers some items with a
   `photos.fife.usercontent.google.com` URL rather than a `video-downloads` one, per item
   and stably (0 of 6 items changed answer on an identical re-probe; `source-path` makes no
   difference; one album gave 4 of 8 on each host, another 3 and 5).

   **I first read the fife host as a display derivative and made `DownloadURL` refuse it.
   That was wrong**, and it would have silently skipped roughly a third of a shared album.
   The two hosts differ in *authentication*, not in fidelity:

   | host | session cookies | serves |
   |---|---|---|
   | `video-downloads.googleusercontent.com` | refuses them / not needed | original |
   | `photos.fife.usercontent.google.com` | **required** — 403 without | original |

   The refusal was an artefact of fetching fife anonymously, which is what the old
   `Fetch` did by construction. Fetched *with* the session, fife returns HTTP 200,
   `Content-Disposition: attachment` carrying the camera's own filename, the item's exact
   advertised resolution, and — decisively — an intact **maker note**, the proprietary EXIF
   block Google's display re-encoder strips and cannot synthesize. A sweep of 22 items
   (stills on both hosts, videos to 4K) delivered full resolution every time, none failed.

   Consequences now implemented:

   - `ErrNoOriginal` is **gone**. There is no known undownloadable item.
   - `contentHosts` maps each host to whether it needs the session; `Fetch` picks the
     transport from it and returns `ErrUnknownContentHost` for anything else, so the
     account's cookies can never be sent to a host named by a remote response.
   - The client keeps a **separate download `http.Client`**: it shares the jar but drops
     the 60 s RPC timeout, which would otherwise have killed any download over ~60 s. The
     live sweep pulled a 335 MB video through it.
   - The listing hint (metadata key `146008172`, flag `37` vs `18`) predicted the *host*
     exactly for stills and not at all for videos. Since the host no longer implies
     availability, the hint is unused — noted only so nobody mines it again.

   Since nothing is undownloadable, the per-item policy setting discussed for this case is
   moot and was not built.

   Caveat worth keeping: "full resolution" here means pixel dimensions matching the item
   listing plus a surviving maker note. That is strong evidence of the original file, not a
   byte-for-byte proof against a known source — which this account cannot supply.
   `TestLiveEveryItemDownloadsAtFullResolution` re-checks it on demand.

   **NEW, 2026-11-02 — `VrseUb` stopped minting for new videos; `pLFTfd` does.** From
   mid-October 2026 — 2026-10-12 on one account, 2026-10-18 on another — every newly added
   video came back from `VrseUb` with `null` at `[1]` and the rest of its answer intact, so
   each run ended `partial` and the videos were written off after five tries. Photos from the
   same nights were unaffected, and so were the videos already held. The website's Download
   command does not use `VrseUb` for these: a captured request shows `pLFTfd` with payload
   `[[mediaKey]]`, answered `[signedURL]` on `video-downloads`. Replayed for an older video
   gpb had already fetched through `VrseUb`, it served a file of the same 13,541,799 bytes.

   `DownloadURL` calls `pLFTfd` only when `VrseUb` answers with the item's record at `[0]`,
   reaches the URL slot, and holds `null` there — for any item, though only videos have been
   seen to. An answer collapsed to nulls, and any other unexpected `VrseUb` answer, is still
   drift: a fallback taken on every surprise would hide the next protocol change behind a
   second RPC that happened to answer. Migration 0020 offers again the items written off with
   exactly this error, since nothing else ever would.

   **Measured 2026-11-03 — `pLFTfd` needs no album id.** Videos reached only through an album
   someone else owns get the longer `VrseUb` answer — 14 slots instead of 5 — and `pLFTfd` is
   asked about them without an album, because the captured request carried none. On the first
   run after the fix, all three such videos on one account downloaded that way, along with the
   seventeen library videos stuck before it, every file the length the content host
   advertised. `VrseUb` still wants the album; `pLFTfd` does not.
2. (?) **Thumbnail URL auth — partially answered, and worse than assumed.** Phase 0 found
   thumbnails live on `photos.fife.usercontent.google.com`, which rejects the app host's
   session cookies: anonymous gets 403, and the full captured cookie set gets redirected
   to `ServiceLogin?passive=true&osid=1` and then to an interactive sign-in. Content hosts
   want a host-scoped `OSID` cookie minted by that passive handshake. Unresolved whether a
   correctly-scoped cookie export (chromedp `storage.GetCookies`, which carries real
   domain/path attributes, unlike a captured `Cookie:` header) succeeds where the spike's
   over-broad jar failed. If it does not, §11's thumbnail cache must be filled through the
   browser rather than the HTTP client — which changes §11's cost model, since thumbnails
   are the highest-volume request class in the system. Retest early in Phase 1.

   **Phase 1 partial:** `Session.Jar()` now exists and preserves real per-cookie scoping,
   so the retest is unblocked — but it needs a signed-in session, which Phase 1 does not
   have on this machine, so the question stays open. One assumption in the original
   write-up is already disproven: `photos.fife.usercontent.google.com` *is* a subdomain of
   `google.com`, so a `.google.com` domain cookie does reach it, exactly as in a browser.
   The missing credential is therefore specifically the host-scoped `OSID`, not the
   account cookies. That narrows the fix to replaying the `ServiceLogin?passive=true&osid=1`
   handshake once per content host and keeping the resulting cookie in the jar.

   **Phase 2 — largely answered, and better than feared.** The download work above fetched
   `photos.fife.usercontent.google.com` successfully using nothing but `Session.Jar()` from
   a warmed-up profile: HTTP 200, no `ServiceLogin` redirect, no bespoke handshake. The
   spike's failure was its over-broad replayed `Cookie:` header, exactly as suspected — a
   properly scoped jar just works. No passive-`OSID` dance is needed, so §11's thumbnail
   cache can stay on the HTTP client and its cost model holds. Still strictly (?) for
   *thumbnail* URLs specifically, which were not themselves retested; but they share the
   host with the download URLs that now demonstrably work.
3. (?) **Session longevity numbers.** "Months, if exercised; rotation roughly daily" is
   community folklore, not documentation. The 12h keepalive default may be tunable way up
   or may need to come down; Phase 1 on the real server will tell.
4. **DECIDED — plain HTTP on the LAN. Reopened and reversed, 2026-08-13.** The original
   sign-off stood on a LAN-trust assumption, with Tailscale as the upgrade and self-signed
   certificates dismissed. Encryption now ships as an off-by-default setting with a self-signed
   or a provided certificate, because the comparison that mattered was not "authenticates
   nothing" against "authenticates properly" but against "encrypts nothing", on a wire whose
   threat model is a listener. Full reasoning, and what it dragged with it — the address moving
   scheme, the health check, the Restart button — in §15. Tailscale is still the answer for
   reaching this from outside the house, which is question 5.
5. (?) **Re-auth reachability away from home.** The tappable `auth_required` link assumes
   the phone is on the home Wi-Fi. If re-auth should work from anywhere, the UI must be
   exposed on a tailnet — which also changes the answer to question 4. Decide whether
   away-from-home re-auth is worth that.
6. (A) **Albums-first scope.** v1 targets album-based curation; `[Library]` whole-library
   mode uses the same machinery but ships only when the timeline enumerator is proven.
   Confirm that album-level backup is the primary need.
   *Settled 2026-08-10:* the enumerator is proven (§5) and the row ships in `all` mode with a
   start date. Picking within the library is deliberately not offered — the presentation
   question that a grid of 122,331 items would raise is left unanswered rather than guessed at.
7. (A) **Never delete local files**, even when items are deleted upstream or unselected
   in the UI (unselect stops future syncs, keeps existing files). Confirm this retention
   policy.
8. (A) **No per-file JSON sidecars in v1**; Google-side metadata lives in SQLite only.
   Confirm — this matters if the pool should be portable into other photo tools that read
   sidecars.
   *Settled 2026-09-22: no export.* What the store adds to the files is album membership, which
   `<photos>/albums/` already shows, and a capture time; an XMP export was weighed and dropped.
9. (A) **Notification = exec hook** wired to the existing Telegram notifier; no built-in
   channels.
10. (?) **Edited photos.** Which variant does the web download endpoint return for edited
    items, and should edits ever trigger re-download? v1 policy: keep first-downloaded
    bytes, never silently replace. Settle after the spike.
11. (A) **Single Google account.** Multi-account would touch profile layout, DB, and
    paths; not designed for.
12. (A) **Deployment defaults to confirm:** port 8080, host paths `/srv/gpb/{data,photos}`,
    web session TTL 30 days idle / 90 absolute, thumbnail cache cap 1 GiB. All are
    config, none are load-bearing; flagged so they are chosen, not inherited.
    *Settled by the release:* published port **8090** (8080 is the port every other home-server
    container wants), host paths the deployer's own — `%h/gpb/{data,photos}` as the template's
    default — and the TTLs and cache cap kept as they were.
13. **RESOLVED — naming.** The binary is `gpb`, and so is the repository; the `takeout-backup`
    name is gone from everything but the checkout path on the box it was first deployed to.
    Settled at the 0.1.0 tag, which is also where the product name stopped being an internal
    matter: "gpb" is the name, "Google Photos" appears only descriptively, and the
    not-affiliated disclaimer lives in NOTICE.
14. **RESOLVED — how to tell a logged-out session from a logged-in one.** The original
    plan leaned on the landing URL: bounce to `accounts.google.com` means signed out.
    Phase 1 disproved it. A logged-out visit to `photos.google.com` is served Google
    Photos' **public landing page** — same host, no redirect — so a URL check reports a
    healthy session for an account that cannot list a single album. Detection now requires
    both a `WIZ_global_data.SNlM0e` token *and* a signed-in account cookie
    (`SID`/`SAPISID`/`__Secure-*PSID` family); logged-out visitors only ever get
    `NID`/`AEC`/`SOCS`. The URL check is kept, demoted to a secondary signal that still
    usefully distinguishes `signin/rejected` (automation block) from ordinary expiry.
    Phase 2 gets the strongest signal available for free — the first real `F2A0H` call —
    and should upgrade the health check to use it.

## 20. Home Assistant (MQTT)

Named a broker in `[mqtt]` and the daemon publishes what the backup is doing, using Home
Assistant's own MQTT Discovery so nothing has to be written in YAML at the other end.

- **Discovery.** One retained config message per entity at
  `<discovery_prefix>/<component>/<topic_prefix>/<object_id>/config`, each carrying the same
  `device` identifiers so the whole set lands as one device. Republished on every connect: the
  last will marks this gpb offline the moment the broker notices it is gone, and a broker that
  lost its retained messages has to be told everything again.
- **State.** One retained JSON message on `<topic_prefix>/state`; every entity reads a field
  of it with a `value_template`. Published only when something has actually changed — a run
  downloading at a few files a second would otherwise put that rate on somebody's broker for
  no information at all. Sampled every 5s, slower than the web UI's poll because this runs for
  as long as the daemon does and each sample counts rows in a database a backup is writing to.
- **Availability.** `<topic_prefix>/availability` carries `online`/`offline`, set as the
  client's last will and said again on the way out, so the entities grey out rather than
  freeze at their last value when the container stops.
- **Control.** Three buttons (back up now, refresh albums, check the Google session) and a
  whole-library selector publish to `<topic_prefix>/command/<name>`; per-album mode goes to
  `<topic_prefix>/album/<id>/mode/set`. Every one of them goes through the same runner and
  store the web UI's buttons use, so a run asked for from a dashboard is refused by the same
  one-run-at-a-time rule as one asked for from the page. The check-session button is the one
  that does not touch the runner: it runs the same warmup as the Google page's "Check now",
  in the background, and the `session_problem` sensor updates when it finishes.
- **Failure policy.** A broker that cannot be reached is retried every 30 seconds, or at once
  when the settings are saved, and the last refusal is shown on the settings page with the
  reason the broker gave. It stops nothing else: a house automation system is not a reason to
  stop backing photographs up, and it is also not a reason to make somebody restart the
  daemon after typing in the password it was waiting for.

## 21. The encrypted vault (`internal/vault`)

The regular backup pool is intentionally plaintext so it is browsable on disk and syncable
unattended (§15). For sensitive media and arbitrary secret files (such as material kept in
Google Photos' Locked Folder), `gpb` provides a separate passphrase-encrypted vault under
`<photos>/vault/` (mode `0700`, configurable via `[vault].dir`), completely isolated from
`media_items`, `/photos/albums/`, the plaintext thumbnail cache, logs, and MQTT.

### Cryptography and container format

Zero third-party cryptographic dependencies are added: everything uses Go 1.26's standard
library (`crypto/hpke`, `crypto/hkdf`, `crypto/sha256`, `crypto/sha512`) and `golang.org/x/crypto`
(`argon2`, `chacha20poly1305`), which was already in `go.mod`.

- **Hybrid post-quantum KEM.** Vault keypairs use Go's stdlib `hpke.MLKEM1024P384()` (NIST
  FIPS 203 Category 5 ML-KEM-1024 combined with P-384 per RFC 9180 / `draft-ietf-hpke-pq`),
  delegating the hybrid combiner to the standard library. The 32-byte root seed is wrapped in
  two XChaCha20-Poly1305 keyslots inside `vault.json`, each binding a canonical fixed-length
  binary AAD covering `vault_id`, slot kind, KDF parameters, salt, and public key:
  1. **Passphrase slot:** Argon2id (`128 MiB`, `t=3`, `p=1`, 32-byte salt), with strict bounds
     validated before invoking the KDF so malformed headers cannot panic or OOM the process.
     Serialized across the process via a shared Argon2 mutex alongside web login verification.
  2. **Offline recovery slot:** 32 random bytes formatted as 56 Crockford Base32 characters
     (14 groups of 4) carrying a 3-byte SHA-256 checksum for typo detection, stretched with
     HKDF-SHA512. Shown once on initialization or rotation; `@media print` restricts printing
     to the recovery card alone.
- **Single-pass streaming blobs (`.gpbv`, magic `GPBVLT01`).** Each file derives a unique
  32-byte `fileKey` via HPKE export-only mode (`HKDF-SHA512`, info bound to `vault_id` and
  random 16-byte `item_id`). Metadata JSON (padded to 512-byte slabs) and optional in-memory
  JPEG thumbnails (padded to 4 KiB slabs, decoded under a 2-slot semaphore and strict pixel
  limits) precede 64 KiB `XChaCha20-Poly1305` body chunks with 1-byte lookahead so a zero-byte
  chunk appears only for an empty file. A fixed 56-byte authenticated footer box records
  `(plaintext_size, plaintext_sha256)` bound to `num_chunks`, followed by an unkeyed 32-byte
  SHA-256 trailer over the ciphertext. This enables single-pass streaming encryption with
  constant RAM, O(1) `io.ReadSeeker` HTTP Range seeking for videos, upfront truncation
  detection before serving any Range byte, and locked bit-rot sweeps (`gpb vault verify`)
  without a passphrase.
- **Symmetrically authenticated index (`index.gpbv`, magic `GPBVIX01`).** Because anyone
  holding `vault.json`'s public key can seal `.gpbv` files while locked, `index.gpbv` must
  *not* use the public-key envelope. It is encrypted symmetrically under
  `HKDF-SHA512(rootSeed, vault_id, "gpb-vault-v1-index-key", 32)` with a monotonic generation
  counter in its AAD, and records each absorbed blob's `header_hash` so absorbed files cannot
  be swapped or substituted while locked. `vault_id` is pinned in `/data/config.toml` so
  locked sealing refuses a tampered `vault.json`, and `Init` refuses to overwrite an existing
  vault when `vault.json` is missing.
- **Seal-while-locked inbox and crash ordering.** Locked deposits land in `inbox/<id>.gpbv`
  via atomic temp-fsync-rename. Unlocking absorbs `inbox/` by committing the updated
  `index.gpbv` *before* renaming blobs into `blobs/`. Structural/cryptographic corruption
  moves a poison-pill file to `quarantine/` (recoverable via `gpb vault quarantine restore`)
  without blocking unlock, while transient I/O errors leave it in `inbox/`. Deletion unlinks
  `inbox/<id>.gpbv` before saving `index.gpbv` and unlinking `blobs/<id>.gpbv` so a crash
  cannot resurrect a deleted item.

### Moving from the library and sync exclusions

Moving a backed-up pool file (`gpb vault move` or the viewer's Vault control) seals the file
first, verifies the sealed SHA-256 against the recorded hash before touching any plaintext,
removes all matching same-SHA-256 pool copies and cached thumbnails (plus matching album cover
caches), forgets the rows with SQLite `secure_delete=1`, truncates WAL frames via
`PRAGMA wal_checkpoint(TRUNCATE)`, and rebuilds album symlinks. Forgetting a row also erases what
search, faces and descriptions stored about it (§23): its vector, its faces, a cover cut from one of
them, any person left with no face at all, name included, and its description. A new copy of the
database follows (§14).

To prevent the next nightly sync from silently re-downloading a moved photo as plaintext,
domain-separated HMAC-SHA256 tokens (`mk:<key>` and `sha256:<hex>`) are stored under private
mode-0700 `/data/vault/` (separate from `/photos/vault/`). `syncer` validates exclusions at
run start and fails **closed** if `exclusions.dat` exists without a valid `exclusion.key`.
Listing skips excluded keys while passing the pre-exclusion wire count to drift/reconcile
checks and counting excluded keys as `knownGround` so `new_only` still stops early; download
discards any newly discovered duplicate `media_key` matching an excluded `sha256` before
committing to `pool/`.

### Web access, mobile UX, and honest limits

- **Transport and session isolation.** Web unlock, setup, recovery, and uploads require HTTPS
  (`r.TLS != nil`) or direct non-container loopback (`127.0.0.1`/`::1` when not inside a
  container listening on a wildcard address, because Podman `slirp4netns` / Docker proxies can
  present external LAN traffic as `127.0.0.1`), unless explicitly opted into via
  `vault.allow_http_unlock`. Unlocked vault handles live in memory per web session, auto-lock
  after `vault.auto_lock` (default 15m, updated only on `/vault/*` requests, swept every 30s,
  and cleared from the browser on expiry and bfcache `pageshow`), and lock immediately on
  logout, restart, credential change, or daemon exit. Failed passphrase attempts persist in
  `/data/vault/guard.json` before KDF execution so restarting the container cannot bypass
  lockout.
- **Media hardening.** Decrypted responses carry `Cache-Control: no-store`, `nosniff`,
  `Referrer-Policy: no-referrer`, and no plaintext-hash `ETag`. Active formats (HTML, SVG,
  XML, JS) are never served inline: anything outside a strict raster/video/audio allowlist is
  forced to `application/octet-stream` with `Content-Disposition: attachment` and
  `Content-Security-Policy: default-src 'none'; sandbox`.
- **Honest limits (containment, not theatre).** (1) While unlocked, the root seed sits in RAM
  (held in an `mmap`/`mlock` + `MADV_DONTDUMP` page as defense-in-depth), alongside the session's
  derived `MLKEM1024-P384` `hpke.PrivateKey` and a bounded 32 MiB RAM-only LRU thumbnail cache on
  the Go heap. Thumbnail cache entries are explicitly zeroed on eviction, item deletion, and
  `Session.Lock()`, and the private key reference is dropped on lock, though Go heap copies
  cannot be guaranteed scrubbed before GC. (2) `index.gpbv` generation
  is authenticated against tampering but not anchored to an external monotonic counter, so an
  attacker with full disk write access can roll back the whole vault directory to an older
  snapshot. (3) `exclusion.key` lives in `/data/vault/` so unattended sync can read it while
  locked; an attacker who compromises `/data/profile` can test Google `media_key`s against it.
  (4) `gpb` never deletes from Google Photos, so moving a photo from the library removes only
  local plaintext — the upstream copy remains in Google Photos until deleted there, along with
  whatever Google has worked out about it.
  (5) Copies gpb cannot reach stay where they are. A browser that has shown the photo may keep its
  thumbnail and the picture itself for up to 30 days, and a person's cover for up to an hour.
  Whatever backs up the host may hold an older pool, an older `state.db` with its names, faces and
  descriptions, or both. What the search, face and description services keep or log of what they
  were shown is theirs to say.
  And erasing a file or a row does not promise that the disk underneath has forgotten it, least of
  all with snapshots or an SSD.
- **Mobile-first web UI.** Across all pages (not just `/vault`), navigation switches to a tab bar
  along the bottom on narrow viewports, album/bundle/run tables stack
  cleanly without horizontal overflow at 360px/430px/768px (verified in headless Chrome by
  `TestMobileNoHorizontalOverflow`), inputs step up to `1rem` on mobile/coarse pointers to
  prevent iOS focus zoom, `.grid-expand` stays visible on touch devices, picking grids offer a
  touch **Range select** toggle alongside Shift-click, both lightbox viewers support swipe,
  pinch-to-zoom, double-tap zoom, and `playsInline` video, and `/reauth` provides a mobile
  full-screen toggle for the noVNC frame.

## 22. Local albums, the API and the Android app (added 2026-12-23)

**A local album is an album row of kind `local`**, and its uploads are `media_items` rows whose key
starts with `local:`. That is what lets the grid, the viewer, `verify` and the `albums/` symlinks
treat them like anything else. It also means every query about the *Google* backup has to leave them
out: `inTheSyncSet`, the backup summary, the review queue and the listing's search for deletions
each say `kind != 'local'`, because a run that took a local photo for one Google had lost would
write it off.

**`/api/v1/` is the pages' own handlers' data as JSON**, not a second way in. It takes the same
sessions, as a bearer token or the cookie, the same password with the same lockout, and the same
transport rule for the vault.

**The app pins, because a home server has nobody to vouch for it.** With a certificate gpb made for
itself there is no authority to ask, so the app shows the fingerprint before it sends the password,
and after that accepts that one certificate for that host and no other. Its session token is kept
encrypted under a key in Android's own key store. Vault thumbnails are kept in memory only, and the
vault locks when the app leaves the screen.

**The released app is signed with one key that is not in this repository.** Android installs an
update only over a copy signed with the same key, so losing it would leave everybody who has the app
uninstalling it to get the next version. `scripts/release.sh` compares the certificate of what it
built with the one written down in it before it publishes anything. A clone without the key still
builds; its release APK is simply unsigned.

## 23. Search by description, and faces (added 2026-12-24)

Two ways to find a photograph that nothing in its listing helps with: by the words for what is in
it, and by who is in it. A third service, added a day later, writes a few sentences about each one.
Each is off until `[search]`, `[faces]` or `[descriptions]` names an address, and with all of them
off the pages are the ones there were before.

**None of them runs inside gpb.** A model wants a runtime and usually an accelerator, and which one
depends on the machine; gpb is one static program of standard library and a few modules, with no
model in the repository. The face models are also licensed for non-commercial use only, which is
not something an Apache-2.0 project can ship. So for each gpb speaks an HTTP API and ships none of
the servers:

- **Search** is any server with the OpenAI embeddings API that takes pictures:
  `POST <url>/v1/embeddings`, a data address for a picture and a plain string for a phrase, which
  for an `embeddinggemma` model is prefixed `task: search result | query: `.
- **Faces** are Immich's machine-learning container: `POST <url>/predict`.
- **Descriptions** come from any server with the OpenAI chat completions API and a model that can
  see pictures: `POST <url>/v1/chat/completions`, one picture and the prompt to a request.

### What the services are shown

`internal/pictures` turns an item into an upright picture. A JPEG, PNG or GIF is decoded from the
file in the pool with the standard library. What it cannot read, a HEIC, a video, a WebP, a DNG or
a broken file, is Google's rendition, which for a video is one still (§11). On the library this was
measured on, of 98,616 items 88,590 are JPEG and 1,303 PNG, so about nine in ten need nothing from
Google; 2,469 are HEIC, 6,135 are videos and a handful GIF, WebP or DNG. A picture above 40
megapixels is decoded on its own, and one above 200 is not decoded here either: it too is Google's
rendition.

Search is sent a picture of 512 px and asks for 70 image tokens; faces are looked for at 1440 px;
a description is written from one of 640 px.

### Search

Measured 2026-12-24, on the home server and on the public pictures of Crossmodal-3600:

- **Small pictures are enough.** At 512 px and 70 tokens the right picture was among the first five
  of 800 for 93.6% of Hungarian phrases, against 93.2% at 1024 px and 280 tokens.
- **A byte a number is enough.** With vectors of 768 signed bytes, as with the `float32` they were
  made from, the right one of 3,600 was among the first five for 80.8%. The vectors of 98,616 items
  are then 76 MB, which is held in memory and compared with every phrase one by one: no vector
  database, and nothing to keep in step with one.
- **Pace, on a CPU:** 25 to 60 ms for a phrase; about 3.6 pictures a second, four to a request and
  four requests at once, and 2.5 sent singly.

The 200 nearest are shown, best first, and not regrouped by month. There is no cut-off score, since
none was measured that separates a right answer from a wrong one, so a phrase that nothing matches
still brings back the nearest there is. A place, a kind and a person narrow what is ranked, not
what has already been ranked, so the 200 are the best of those allowed. The vectors of the last
hundred phrases are remembered in memory, so turning a filter does not ask the service again.

Each vector is stored with the model, the picture size and the token count it was made under.
Vectors made under different ones rank against each other wrongly while looking right, so they are
never mixed: changing the model means looking at the whole library again.

### Faces and people

Measured the same day, `buffalo_l` at 1440 px does 8.5 to 11 pictures a second with four at once,
and found 1,941 faces in 1,000 photos.

**Grouping is where it goes wrong quietly, so it was measured first.** Chaining neighbours, the
obvious way, merged people at a cosine distance of 0.5: 109 faces shared a photo with another face
of the same group, which two faces of one person cannot do (at 0.4 it was one). Adding faces one at
a time to the nearest person already known was stable at 0.4 to 0.5, in whatever order they came.
That is what gpb does:

- The five nearest faces within 0.45 that have a say vote on where a new face goes, and no
  person is given two faces in one picture.
- Where none of them is anybody's yet, a person is made only once the same face is in three
  different pictures, so a passer-by in one frame does not become a tile. Copies of one picture
  count once.
- People whose faces are on the whole within 0.40 of each other are offered as "Are these the same
  person?", and never two who are in one photograph together. "No" is remembered.
- "Not this person" is remembered against the face, which keeps everybody it has been taken out
  of and not only the last. It cannot be voted back into any of them, and neither can a face that
  is nearer to it than to any face still counted as theirs.

The names, and the rest of what the owner has decided (who is hidden, who was merged or kept
apart, who is not in which photo), are what cannot be made again. That is why faces stored from one
model are not scanned over when the model changes: their vectors cannot be compared with the new
one's, and starting again would throw all of that away. The page says so and waits for the owner.

### The sweep

The daemon looks through the backup from the moment it starts, every quarter of an hour and after
each run, newest first, in batches of 16, asking both services at the same time. Before a round
each is asked about a picture made in the program: an address, a key or a model that does not work
then shows up on the settings page and marks no photograph. A service that does not answer is left
alone for five minutes while the other carries on, and so is one that passes that test and then
fails 20 pictures in a row for no clear reason. Only an HTTP 400 or 422 says something about the
picture itself: that one is marked unreadable and tried again after a week, and after any other
failure it goes on waiting. Google is asked as in §11.

A first pass takes many hours, so a finished backup, "Start again" and "Delete all face data" make
one that is under way start over from the newest photo: what is new does not wait for the end of
what is old.

### Descriptions (added 2026-12-25)

The third service writes two or three sentences about each backed-up photo, and Info shows them.
The model is given no thinking budget, so that a reasoning model does not spend its answer on
itself. What it writes is machine-written and can be wrong, so it is asked to say only what is
certainly visible and to guess no names, and the search does not use it: What compares a phrase
with the picture itself, and a wrong sentence would only put a wrong picture among the right ones.
Measured, with four at once, a picture takes about 0.2 s, so a first pass over 100,000 is between
five and six hours of work. HEICs and videos come on top, since their pictures come from Google at
one a second: the 8,604 counted above are nearly two and a half hours more, which with the default
hours makes it a job for two nights.

What shapes the rest is that such a server is often shared. It may run several large models on the
same graphics cards, sleep when nobody uses it, and load whichever model a request names, pushing
out the one somebody is using. So:

- **It has a loop of its own.** It keeps other hours than the sweep and waits for another server,
  and must never hold up search and faces while it does.
- **`/health` is asked before every request**, and every two seconds while some are under way. It
  takes no key, does not wake the server and does not count as use, so looking costs nothing. gpb
  sends only while its model is loaded and no other is loading. When that stops being so, what is
  under way is cancelled, those pictures stay waiting and nothing is held against them. A server
  whose `/health` says nothing about models is another kind of server, and is simply asked.
- **It keeps hours.** Every request keeps the cards awake, so by default gpb asks only at night.
- **A sleeping server is woken by one single request**, which is given five minutes, because waking
  was measured at about 8 seconds and at worst two and a half minutes. Nothing goes beside it until
  `/health` says the model is there, and nothing is sent unless there is an opened picture to send:
  nobody's server is woken to find that there is nothing to do.
- **Getting nowhere ends.** After the service was found down there are at most three more tries in
  the night, after 5, 15 and 45 minutes, and then none until the next one, so that a broken server
  can still go to sleep. A finished backup does not start the count again; a restart of gpb does.
- **One 503 is no reason to rest.** Two requests at the same moment get one about once in twenty
  although nothing is wrong. That picture is tried again after about a second, and only three in a
  row with no success between them make gpb rest, for 10 seconds, doubling to five minutes.
- **A test picture says whose fault a failure was.** A refusal, or an answer that cannot be used,
  cut off, empty or too long, may be the picture's doing or the service's. A picture made in the
  program is sent: if that works, the photo is marked and asked about again after a week; if it does
  not, the service is down and no photograph is marked.
- **A picture that only times out is given up for the night**, once the test picture has passed, so
  that one impossible photograph is not sent again and again until morning. It is remembered in
  memory only.
- **The old text stays until the new one is there.** Another model or language asks about the whole
  library again, which takes hours. Meanwhile each photo keeps what was written before, and a
  failure under the new settings does not take it away.

### What is stored, and what erases it

Migration 0021 adds the vectors, a row for each picture a service has been asked about, the
people, their faces, whom each face has been taken out of, the pairs kept apart, and one row of
state. All of it but the names and the owner's other decisions is derived from the files.
Forgetting an item, which a move to the vault and `gpb duplicates` do, erases everything about it,
and a person left with no face goes with it. "Delete all face data" erases every face, person and
name, and unless told otherwise also stops the looking, a choice the database holds across
restarts. Either way the WAL is truncated and a fresh copy of the database replaces the one that
still held it (§14). Migration 0022 adds the descriptions, one row for each photo asked about.
Forgetting an item erases its row too, and "Delete all descriptions" erases them all, with the WAL
truncated and the copy replaced as for the faces. §15 has what this adds to the threat model and
§21 the list of copies that are out of reach.

### On the pages

`/photos` takes `find` and `person` beside `place` and `kind`, and every link keeps the others. A
person's page is the same grid under a header that renames, hides, merges, and takes photos away;
while photos are being ticked it pages and has no timeline, which would take the rows nobody is
looking at out of the page and their ticks with them. An unknown person is a 404 and never the
whole library. The navigation leads to `/people` only while faces are on or some are stored; opened
by its address without either, the page says how to turn them on. `/api/v1/` has the same operations
for the app (§22). The viewer's Info panel and the app ask `/api/v1/photos/{key}/info` for the people
in one photo, and the answer says beside them whether it has been looked at (`done`, `waiting` or
`off`), so that nobody found is told apart from nobody looked for. The same answer carries the
description, left out while there is none, and a `description_state`: `done` once the photo has been
asked about under the present model and language, with or without success, `waiting`, or `off`. A
text stored earlier is sent whatever the state. A search is in the address of the page, so it can be
reloaded and shared between one's own devices, and for the same reason it is in the browser's
history and in the log of any proxy put in front of gpb.

### Video download restrictions and pacing

Google Photos enforces a "Content distribution" restriction on accounts that pull many large
videos in a burst, refusing further video downloads for roughly 24 hours while leaving listings
and photo downloads working. Retrying aggressively against that refusal keeps resetting the
impression of scraping and charges permanent failure counts against videos that were never
broken.

To stay well below the trigger and fail safely when it fires anyway, video downloads carry
their own controls separate from photos:

- **Dedicated pacing and caps.** Inside the shared worker pool, at most `video_workers`
  (default 1) slots may fetch videos at once, while those same slots still pick up photos when
  no video is ready and the remaining workers fetch only photos. A quiet period (`video_pause`,
  default 10s) separates video attempts, and per-run caps (`max_videos_per_run`, default 50;
  `max_video_bytes_per_run`, default 5 GiB, counting wire bytes actually transferred and always
  admitting at least one video per run) spread a large video backlog across nights without
  starving photos.
- **Hardened failure classification.** `gphotos.Fetch` rejects redirects to the sign-in host
  (as `ErrSessionRejected` on cookie-bearing hosts like `photos.fife`, and as `ErrUnexpectedHTML`
  on anonymous hosts like `video-downloads` so the video breaker catches them without a false
  sign-out) and HTML bodies (by content type and leading markup sniff — checked before
  `ErrRangeIgnored` so a 200 HTML refusal on a resumed `.part` never deletes staged bytes — and
  before announcing or writing any bytes) as `ErrUnexpectedHTML`. It preserves `HTTPError`
  (status code and `Retry-After`) on 401/403/410 responses, and marks a `pLFTfd` 403 following a
  healthy `VrseUb` response as `ErrDownloadRestricted` while still keeping `ErrSessionRejected`
  wrapped (and excluding `ErrDownloadRestricted` from `OutcomeAuthRequired`).
  `ErrSignedURLRejected` retries at most once; `ErrUnexpectedHTML` and `ErrDownloadRestricted`
  are not retried; a restriction carrying `Retry-After` of an hour or more stops retrying
  immediately.
- **Independent video breaker and persistent cooldown.** A separate counter tracks consecutive
  video restriction failures (`ErrSignedURLRejected`, `ErrUnexpectedHTML`,
  `ErrDownloadRestricted`, HTTP 429) and is never reset by photo successes. Reaching the
  threshold (3) or receiving a long `Retry-After` trips a persistent cooldown stored in
  `video_cooldown` (migration 0023) for at least `video_cooldown` (default 24h) or the server's
  `Retry-After`, whichever is longer. The tripping video — and any in-flight video finishing
  after cooldown is active — returns to `discovered` so its `fail_count` is not charged, and
  does not trip the run's general circuit breaker. Subsequent runs skip videos (querying
  `PendingWithoutVideos` so `--limit` and the feeder never stall behind them), keep `.part`
  files intact during staging cleanup, surface a banner linking to `/runs` (with a manual
  "Resume videos now" action), notify once via the `video_restricted` event, and publish
  `videos_paused` to Home Assistant.

### Photo and video ZIP batch downloads (`pLFTfd`)

Individual downloads cost one RPC plus one GET per item, which turns a large photo backlog into
tens of thousands of requests and triggers video bursts more easily. The website's multi-select
Download path calls `pLFTfd([[k1, k2, ...]])` and returns a single `video-downloads.googleusercontent.com`
ZIP URL covering all requested items together.

**Live measurements (2026-12-28, `gpb probe --batch`, real Google Photos account):**

- `pLFTfd([[k1, k2, ...]])` with `source-path=/` mints a single `Photos.zip` URL covering photos,
  videos, Pixel Motion Photos (`.MP.jpg`), and mixed own + shared album items without any album ID.
- All 4/4 mixed entries matched their individual original downloads byte-for-byte (identical
  SHA-256), and entries arrived in the exact requested `mediaKeys` order (verified forward,
  reversed, mixed own + shared, and with duplicate filenames).
- Duplicate filenames receive a `(1)` suffix while preserving request order.
- Response headers are `Content-Length: -1` (chunked) and `Accept-Ranges: none` (no byte-range
  resume; entries are deflate-compressed).
- **Live Photo expansion:** An iPhone Live Photo (normally a single `Photos.zip`) flattens into
  two separate entries (`IMG_0138.jpg` + `IMG_0138.mov`) inside a multi-item ZIP, making
  `len(entries) > len(requested)` and shifting subsequent positional slots if accepted blindly.

**Design and fallback rules:**

- **Optional source upgrade.** `BatchSource` (`DownloadBatch`) is optional on `syncer.Source`;
  `*gphotos.Client` implements it while existing test fakes stay unchanged. Batching is controlled
  by `limits.photo_batch_size` (default `25`) and `limits.video_batch_size` (default `5`), where
  `0` or `1` downloads that kind individually.
- **Keep resume intact.** `takeBatch` splits consecutive items without a staged `.part` file and
  without a local key; any item with an existing `.part` file is dispatched singly so Range resume
  is preserved.
- **Keep caps, pacing, and cooldown honest.** Photos and videos stay in separate batches. Video
  batches occupy one `video_workers` slot, pause for `video_pause` after finishing, count wire
  bytes toward `max_video_bytes_per_run`, and cap batch length by the remaining `max_videos_per_run`
  and `MaxItemsPerRun` budget. During active video cooldown — or after a photo batch hits a 403,
  HTML response, or 429 — photo batching turns off for the rest of the run so photos fall back to
  single-item `VrseUb` (`photos.fife`).
- **Keep `pLFTfd` 403 distinct.** `BatchDownloadURL` keeps HTTP 403 as `ErrSessionRejected` rather
  than `ErrDownloadRestricted`, so falling back to single-item `VrseUb` cleanly separates a dead
  session from a `pLFTfd`-only restriction.
- **Validate before committing; discard and fall back on any mismatch.** Each batch streams to a
  `.batchzip` file in `.tmp` (cleaned up automatically by `discardStaleParts` after a crash).
  Before extracting, the archive must open cleanly, have `len(entries) == len(requested)` (catching
  Live Photo expansion and missing items), carry a usable sanitized filename on every entry, and
  pass kind compatibility (rejecting obvious video extensions or container headers at offset 0 —
  without misclassifying HEIC/AVIF `ftyp` or JPEG Motion Photos — in photo slots, and obvious still
  extensions in video slots). Validation failures discard the ZIP and fall back to individual
  downloads. Corrupt entries (`zip.ErrChecksum`, `zip.ErrFormat`, unexpected EOF) fall back only
  for the uncommitted remainder.
- **Reuse per-item commit rules.** Extracted entries stream through SHA-256 into `.part` files,
  respect vault SHA-256 exclusions (skip and forget the excluded item while committing the rest),
  share duplicate bytes via hardlinks (`commitSharingAHeldCopy`), fsync, and rename atomically into
  the pool. A video batch returning a restriction with `Retry-After >= 1h` trips the persistent
  cooldown immediately with zero fallback requests and returns all items in the batch to
  `discovered` without charging `fail_count`.
