# Changelog

## 0.9.4 — 2027-01-02

- **Photos and videos can now be starred inside albums and vault albums.** Each item in a
  regular album (`/album/{id}`, Google Photos or local) and each photo/video in the vault has a
  star toggle that saves in place, and the album toolbar and vault toolbar gain a `★ Favourites`
  filter that narrows the grid to starred items. Pagination, timeline windows, picking, vault
  files and the Android album detail and vault screens follow the filter, so a filtered view
  only picks or clears what it shows.
- **Favourites are stored locally by gpb.** Regular items gain a `media_items.is_favourite`
  column (migration 0024) that survives re-listing; vault items keep a `favourite` flag in the
  encrypted vault index. `PATCH /api/v1/items/{key}` and the vault item PATCH accept
  `favourite`, and the Android app exposes the same star toggle and Favourites filter.

## 0.9.3 — 2026-12-29

- **The `/vault` list page now stays responsive on large encrypted libraries.** `/vault` paginates
  media and files at 200 items per page (with a `?page=` / `?fpage=` fallback when JavaScript is
  off) and moves per-item edit forms and album checkboxes into one shared Edit dialog (plus a
  no-JS fallback at `/vault/item/{id}/edit`), removing the `items × albums` DOM explosion. With
  script enabled, the media grid virtualizes like `/photos`: only rows near the viewport are
  mounted, unfinished off-screen thumbnail loads are parked and cancelled, 200-cell windows arrive
  on demand from `/vault/cells`, and the lightbox steps smoothly across the entire vault with
  mouse-wheel, click, pinch and keyboard zoom.
- **Vault thumbnail serving is now parallel, thumbnail-only and cached in RAM per unlocked
  session.** `Session.ReadThumbnail` and `Session.OpenBlob` release the session lock before disk
  I/O and post-quantum HPKE decapsulation, reuse the session's derived `MLKEM1024-P384` private
  key, look up entries in O(1) without taking `vault.lock` when `index.gpbv` has not changed, and
  read only the thumbnail box (skipping EOF seeks, footer authentication and metadata JSON
  decoding). Repeat thumbnail reads hit a bounded 32 MiB RAM-only LRU cache per unlocked session
  whose slices are explicitly zeroed on eviction, item deletion, index reload pruning and
  `Session.Lock()`, while keeping `Cache-Control: no-store` in the browser and never writing
  plaintext thumbnails to disk. Both the web UI and the Android app benefit immediately.
- **Vault albums now open as dedicated album views on the web and in the Android app.** Opening a
  vault album shows a focused page titled after the album with a back link, album-scoped upload
  and redirect targets, rename/delete/download controls, and an independent scroll position on
  Android (re-tapping the Vault tab returns to the vault root).

## 0.9.2 — 2026-12-28

- **The Android app now shows active video download cooldowns and lets you resume them.** When
  Google has restricted video downloads and gpb is in cooldown, the app's Dashboard shows a
  warning card with the resume time and reason alongside a **Resume videos now** button (for
  after verifying the account with Google), while photos keep backing up. The mobile API exposes
  this as `video_cooldown` in `GET /api/v1/status` and clears it on `POST /api/v1/videos/resume`;
  older servers omitting the field continue to work as before.

## 0.9.1 — 2026-12-28

- **Request pacing, video pauses and nightly sync launches now carry jitter** so sustained
  backups no longer tick at exact clockwork intervals against Google. The shared request limiter
  adds up to half a request interval of random spread while staying at or below
  `requests_per_second`, `video_pause` adds up to +50% random jitter above the configured floor
  between consecutive videos and fallback retries, and each night's `sync_at` launch is shifted
  by a deterministic per-day, per-install offset within `[0, 15m)` that survives restarts and
  handles DST transitions, midnight wraparound and manual runs without double-running.

## 0.9.0 — 2026-12-28

- **Videos now carry their own download limits and a 24-hour restriction guard.** Google Photos
  can temporarily restrict video downloads for 24 hours under its "Content distribution" policy
  when an account pulls many large videos in a burst, and retrying against that refusal risks
  account action. Within the shared worker pool, at most `video_workers` (default `1`) slot
  downloads videos at a time without starving photos, with a `video_pause` (default `10s`)
  between video attempts and per-run caps of `max_videos_per_run` (default `50`) and
  `max_video_bytes_per_run` (default `5 GiB`, counting wire bytes transferred and always admitting
  at least one video). A separate video restriction breaker — never reset by photo successes —
  watches for video 403/429 responses, sign-in redirects on anonymous content hosts, HTML refusal
  pages (checked before `ErrRangeIgnored` can discard a `.part` file), and `pLFTfd` 403 refusals,
  tripping a persistent SQLite cooldown (`video_cooldown`, default `24h`, or longer if Google
  sends a longer `Retry-After`) without charging permanent failure counts or deleting partial
  files. Photos keep backing up during cooldown, every web page shows a live warning banner
  linking to `/runs` with a **Resume videos now** button (for after verifying the account with
  Google), the daemon fires a one-time `video_restricted` notification, and Home Assistant gets a
  `videos_paused` problem sensor.
- **Photos and videos can be downloaded in `pLFTfd` ZIP batches.** Measured live against Google
  Photos, multi-item `pLFTfd` serves byte-for-byte original photos, Pixel Motion Photos and videos
  (including shared-album items without an album ID) in exact request order inside a single
  `Photos.zip`, slashing request volume by up to 25×. Batch sizes default to `photo_batch_size = 25`
  and `video_batch_size = 5` (`0` or `1` downloads individually). Every archive is validated for
  intact central directory, exact entry count (catching Live Photos that expand into two files)
  and media-kind match before committing; any mismatch, error or existing `.part` resume falls
  back cleanly to single-item downloads.
- **Limits edited on `/settings` take effect on the next backup run without a restart.** All new
  batch and video limit fields live under the **Limits** card, and the runner reloads `[limits]`
  from `config.toml` at the start of every pass.
- **`gpb probe --batch` measures multi-item `pLFTfd` downloads live**, streaming ZIP entries from
  disk to report host, headers (`Content-Length`, `Accept-Ranges`), EXIF, request-order matching
  and byte-for-byte SHA-256 comparison against backed-up files without touching the pool or
  database.

## 0.8.1 — 2026-12-28

- **Whole folders can be uploaded to the encrypted vault, and each directory becomes a vault
  album.** Both the unlocked upload box and the locked seal box on `/vault` accept dropped folders
  and carry a **Choose folder** button alongside the file picker. Subfolders become albums named
  after their path (such as `Trip / Day 1`), reusing an existing vault album when the name matches
  and combining with any album selected in the form. Album names travel inside each item's
  encrypted metadata rather than in plaintext on disk or in redirect addresses, so folders sealed
  while the vault is locked still land in their albums on the next unlock. OS metadata files such
  as `.DS_Store`, `Thumbs.db`, `desktop.ini`, `._*` sidecars and `__MACOSX` directories are
  skipped inside uploaded folders, while individual files you pick directly are kept as before.
- **`gpb vault add` now accepts directories as well as files**, plus an optional `--album` flag.
  It walks subdirectories recursively, follows symlinks to regular files while skipping directory
  cycles, non-regular files and the vault's own directory, and seals each file with its folder
  album encrypted in the envelope.

## 0.8.0 — 2026-12-25

- **Every photo can be given a description.** With a chat server whose model can see pictures, gpb
  writes two or three sentences about each backed-up photo, and Info shows them, on the web and in
  the app. It is off until you give it an address, on the settings page or under `[descriptions]` in
  `config.toml`, and reduced copies of your pictures go to that address and nowhere else. By default
  it writes at night, from 23:00 to 07:00. Where the server says which of its models are loaded, gpb
  looks at its `/health` before each request and never asks for a model that is not loaded while the
  server is awake. On the machine it was measured on a picture took about 0.2 s with four at once,
  which makes 100,000 pictures between five and six hours, and longer with many HEICs and videos,
  whose pictures come from Google at one a second: the first pass can take more than one night, and
  after it there is only what is new. The descriptions are machine-written, can be wrong, and are
  not used by the search. Moving a photo to the vault erases its description, and Settings can
  delete them all. `/api/v1/photos/{key}/info` carries the text as `description`, beside a
  `description_state`.
- **The Android app goes to the next photo when you swipe.** An open photo took every drag for
  itself, zoomed in or not, in the library and in the vault alike. Now it does so only while it is
  zoomed in.
- **The empty strip above the app's tabs is gone.** Every screen left room for the phone's own
  navigation bar a second time.
- **Info under a photo says who is in it, on the web and in the app.** It lists the people gpb has
  found there, named or not and never the hidden ones, and each leads to their photos. A photo that
  has not been looked at for people yet says so. The API has it as `/api/v1/photos/{key}/info`.

## 0.7.0 — 2026-12-24

- **Photos can be searched by what is in them.** The Photos page gets a **What** box beside
  **Where**: type "a dog on a beach" and it shows the 200 photos and videos closest to that, best
  first. It can be combined with a place, with Photos or Videos, and with a person. It needs a
  server of its own that speaks the OpenAI embeddings API and takes pictures, and it has no
  cut-off, so words that nothing matches still bring back the nearest there is.
- **There is a People page.** With Immich's machine-learning server beside it, gpb groups the faces
  in your backup. You can name people, hide them, merge two that are one, answer "Are these the same
  person?", take photos away from somebody they are not in, and erase all of it at once. The models
  that server usually runs are licensed for non-commercial use only.
- **Both are off until you give gpb an address**, on the settings page or in `config.toml`, and the
  deploy guides say how to run the two services where only gpb can reach them. Once they are on,
  reduced copies of your pictures go to those addresses and nowhere else, and gpb works through the
  backup in the background. For a HEIC or a video it asks Google for a picture, at most one a second
  and never during a backup.
- **Moving a photo to the vault erases what search and faces knew of it**, a person left with no
  other photo included. So does `gpb duplicates --delete` for the copy it removes, and the daemon
  then makes a new copy of its database without waiting for the week to be up.
- **The API has the same** under `/api/v1/`: a search, the people and what can be done with them,
  and a `person` to narrow `/api/v1/photos` by.
- **The Android app searches by description and has People.** Its grids also keep their place when
  you come back from a photo.
- **The Android app lets go of a photo you move to the vault.** The viewer closes instead of going on
  showing it, and the pictures the phone had cached are cleared, as they now are when you log out.
- **Enter in a settings field saves.** With an MQTT broker set, it asked the broker to connect again
  and dropped what had been typed.
- **A network that changes under the Google check no longer looks like a sign-out.** It could happen
  in the first seconds after a container starts: gpb asked you to sign in again although nothing
  was wrong, or ran Chrome without its sandbox until the next restart. It now tries the page once
  more and leaves the sandbox alone.

## 0.6.1 — 2026-12-24

- **The Photos page and the app can show only videos, or only photos.** The choice stays while you
  search for a place, scroll, or turn a page. `/api/v1/photos` takes it as `kind=video` or
  `kind=photo`.
- **The Android app scrolls through the whole library.** The Photos tab, and any album, stopped after
  the first page or two, so most photos could only be reached by searching for them.

## 0.6.0 — 2026-12-23

- **There is an encrypted vault for what should not lie on a disk in the clear.** Photos, videos
  and any other file can be sealed behind a passphrase of its own, separate from the one for these
  pages. Files can be added while the vault is locked, and nothing can read them back until you
  unlock it, the daemon included. A recovery key is shown once when the vault is made: keep it,
  because without it and without the passphrase nobody can open the vault, gpb's author included.
  Setting up, opening and uploading need HTTPS, which the settings page can turn on. The encryption
  is a hybrid that is meant to hold against a quantum computer too; DESIGN.md §21 says how it is
  built and what it does not protect against.
- **A backed-up photo can be moved into the vault.** gpb checks the sealed copy against the
  original before it removes any plain one, and later backups leave that photo alone. It never
  deletes anything from Google Photos, so the original is still there until you delete it yourself.
- **Albums can live only on your server.** A local album takes uploads from the browser or the app,
  never goes to Google, and sits in `albums/` beside the others. Any album can be downloaded as one
  zip file.
- **There is an Android app**, attached to this release as `gpb-0.6.0.apk`. It browses the library,
  answers the review queue, uploads to local albums and the vault, takes files from Android's share
  sheet, and saves photos or whole albums to the phone. It needs Android 8 or later. It asks you to
  confirm the fingerprint of a certificate gpb made for itself, once, and refuses any other after
  that.
- **The pages were redrawn, with a phone in mind first.** On a small screen the navigation is a bar
  along the bottom, tables fold into cards, and the photo viewer follows swipes and pinches. The
  album list can be narrowed to the albums being backed up, or to the local ones.
- **The app talks to a JSON API under `/api/v1/`**, signed in to with the web password, for anybody
  who would rather write their own.

## 0.5.5 — 2026-12-23

- **The album list has a "Backed up first" switch.** The albums being backed up used to sit above
  the rest only until you clicked a column heading, while the heading still said "Created" as if
  the list were in plain date order. They now lead each table under any column you sort by, the
  switch beside Favourites turns that off, and the choice is remembered in your browser and shown
  in the address, including the Albums link in the top bar. It is on by default.
  Contributed by Mihaly Laszlo Molnar.
- **Session checks tolerate slower Chrome starts, retry soon when one fails, and can be triggered
  from Home Assistant.** Chrome's start, connect and whole-attempt warmup timeouts are now longer
  and configurable under `[browser]`, a check that could not be made is retried on a configurable
  `schedule.warmup_retries` ladder (5m, 15m, 1h by default) before falling back to the keepalive
  interval, and Home Assistant gains a "Check Google session" button. Contributed by Mihaly Laszlo
  Molnar.
- **Unfollowing a large album mid-run or hitting a repeated unrecognised download host no longer
  trips the circuit breaker.** Items skipped because their album was unfollowed mid-run and items
  repeating the same unrecognised-host refusal are kept out of the breaker's count, while first-time
  unknown hosts still count and are still refused.
- **Built with Go 1.26.12**, with updated dependencies, GitHub Actions CI (`go test` and
  `govulncheck`), and Dependabot configuration. Contributed by Mihaly Laszlo Molnar.

## 0.5.4 — 2026-11-03

- **A few items that keep failing the same way no longer cancel the whole night.** From late
  October a dozen videos Google would not hand out a link for came back first every night, and
  eight of them failing in a row tripped the safety stop meant for a broken server, so for four
  nights nothing was listed and nothing was backed up. An item failing exactly as it failed last
  time now says something only about that item, and the run carries on past it. A failure on an
  item with no history still counts, so a real change on Google's side still stops the run.

## 0.5.3 — 2026-11-03

- **New videos back up again.** From mid-October Google stopped handing out a download link for
  newly added videos through the call gpb used, so every one of them failed, each night's run
  ended partial, and after five tries the videos were written off. gpb now asks the call the
  Photos website's own Download button uses, and only when the first one answered in full but
  for the link; any other surprise is still reported as Google having changed something.
  Contributed by Mihaly Laszlo Molnar.
- **The videos already written off are tried again.** The upgrade puts every item that failed
  for exactly that reason back in line for the next run, with its failure count cleared. A video
  reachable only through an album someone else owns may still fail: whether the new call needs
  that album's name has not been measured yet.
- **Built with Go 1.26.10**, for fourteen standard-library fixes gpb's own code reaches, eight of
  them in the HTTP stack it serves its pages and talks to Google with.

## 0.5.2 — 2026-10-07

- **The top bar says which release is running**, beside the gpb name, on every page once you are
  signed in. The login page leaves it out, so it tells a stranger nothing about which bugs to try.

## 0.5.1 — 2026-10-07

- **The library's two walk boxes read as one setting.** The weekly walk now sits under the box it
  qualifies, lined up with its words, says "Still walk the whole library once a week", and fades
  while that box is off. Checkboxes take the page's accent colour, and the keyboard focus ring
  sits closer around them.

## 0.5.0 — 2026-10-07

- **A nightly run no longer rewrites the library to say nothing has changed.** Every walk wrote
  each item it went past back to the database with the moment it saw it: 97,860 row updates a
  night on the 52,608-item library this was measured on, and 11 GB of disk writes inside one
  run, at 27 MB/s, on a day whose real work was three downloaded files. A walk now keeps what it
  saw in memory and tells the database only what differs, so an item listed exactly as it is
  already held, and a membership already recorded, are left alone. Deletions are noticed as
  before, from what an album held when the walk began less what the walk went past. This alone
  leaves a run as long as it was, since that time is Google's pacing — the next item is what
  shortens it — but the disk under it is no longer busy for the length of it.
- **The library can look only for what is new.** A new box under "Your whole library" stops
  the nightly walk at the first page of photos it already holds — one page instead of about
  175 on that same library, where the walk was half of every night. The timeline is ordered by
  capture date rather than upload date, so a photo uploaded with an old date sorts below where
  the walk stops; a second box, on by default, still walks the whole library once a week to
  find those and to notice deletions further back. A deletion among the photos the walk read
  is noticed the same night, unless it was taken within two days of where the walk stopped.
  Moving the date back makes the next walk a whole one, with the weekly walk on or off. The
  albums are walked in full every night, as before.
- **The Activity page says when each run finished and how long it took**, beside when it
  started, and fits a phone: there it keeps the start, the outcome and what was downloaded.
- **A photo deleted from Google while it was downloading stays written off.** The download
  finishing afterwards used to mark it backed up again, leaving it neither in the review queue
  nor noticed the next time it went. An album's "to review" badge now counts only what the
  review queue will actually show.
- **Turning https off no longer locks out the browsers that used it.** The right password led
  back to the login page: a browser will not let an http page replace the secure cookie it was
  given over https, and both used one name. Each now has its own, so everyone signs in once
  after upgrading. On 0.4.2, deleting the site's cookies in the browser gets you back in.
- **Upgrading drops three columns from the database:** the last-seen time on every item and
  every album membership, and the item's MIME type, which nothing ever read. It adds the
  library's two new settings and the date of its last whole walk. On a copy of a 97,428-item
  database the migrations that drop the columns took under a second. It is one-way: 0.4.2
  names the dropped columns in every query that reads an item, so against an upgraded database
  it can neither back up nor show a grid of photos. Copy `state.db` aside first if you might
  want to go back. Every browser has to sign in once more, because the session cookie has a new
  name.

## 0.4.2 — 2026-09-23

- **The overview's "on disk" now includes the second copies not yet linked.** 0.4.1 counted a
  photo held under two keys once, even while an older release still kept it as two files, so a
  pool `du` measured at 1,432 GB read as 854.6 GB. Those files are now added in, and named on
  the line under the figure until the linking pass has made them one.

## 0.4.1 — 2026-09-23

- **The overview says what the backup takes on disk, and how much of it is video.** The size
  was one small grey figure under the meter; it is now a figure beside the counts, with what the
  photos and what the videos take under it. A photo held under two keys is counted once, and a
  motion photo counts as a photo.

## 0.4.0 — 2026-09-23

- **A photo held under two keys is now one file on disk.** Google gives one photograph a key in
  each album and another on the library timeline, so a library followed alongside its albums
  fetched it twice: 20,795 photos and 626 GB of the pool this was built against. A download
  whose bytes are already held, and still hash to their record, becomes a hardlink to that file,
  and every backup ends by linking whatever copies are still separate — both re-read and checked
  first, one that does not check out left as it is. **The first backup after upgrading converts
  every copy an older release made, which on a large pool is hours of reading;** the Review page
  counts what is left and has a button to do it sooner, and so does `gpb duplicates --link`
  between backups. Each key keeps its row and its name, so every album still shows the photo.
- **Anything that copies the pool elsewhere now has to keep hardlinks** — `rsync -H`, or the
  copy stores those photos twice again. Both deploy guides say so.
- **The overview's "on disk" counts a shared photo once.** Until the first linking pass has run,
  it reads lower than the disk really holds by what is still kept twice.
- **The daemon re-reads the whole backup once a month** and checks every file against its hash,
  since the container has no cron to run `gpb verify` from. It never starts during a backup,
  repairs nothing, and fires the notify hook as `verify_problems` if anything has rotted;
  `<data>/verify.last` says when it last finished and what it found.
- **`gpb probe` asks Google for an item exactly as a run would and says what came back** — the
  host, the type and size, whether it is a motion photo carrying its video or only declaring
  one, a zip, and whether the bytes match the file kept. It changes nothing, and prints the host
  of a signed address, never the address. It is for three questions a backup cannot answer about
  itself: motion photos, edited photos, and how long a download address stays good.
- **Signed download addresses no longer reach the log or an item's recorded error.** A failed
  fetch used to repeat its whole URL, which is a credential for that file for as long as it
  lives. Logs written by an earlier release may still hold some.
- **Built with Go 1.26.6.** 1.26.4 carried eight vulnerabilities in code gpb reaches.

## 0.3.3 — 2026-09-14

- **An idle daemon no longer spends a tenth of a core counting the backup.** The Home
  Assistant bridge asked for the backup-set counts every five seconds, and counting them walks
  every item — two seconds of one core over 97,000 with the pure-Go SQLite, on the store's
  single connection, whether or not anything had changed. The counts are now remembered and
  recounted every 30 s while a run is going and every 5 min otherwise; the activity, the
  session state and what is downloading are still reported every five seconds.

## 0.3.2 — 2026-09-14

- **The Review page took nine seconds, and every other page waited behind it.** The list of
  written-off copies 0.3.1 put on the page joined every write-off against every backed-up row,
  with no index either side; on a library of 97,000 that was 8.9 s on one SQLite connection,
  so the whole site stalled while anyone had Review open. Two indexes and the same rule in two
  indexable halves bring it to 2 ms, and the review flag a write-off is given during a run is
  faster by the same measure.

## 0.3.1 — 2026-09-14

- **The written-off copies can be removed from the Review page.** A third section counts the
  written-off files whose photo is still backed up under another key, shows the copies that
  stay, and has one button that does what `gpb duplicates --delete` does: each kept copy is
  re-read and checked against its hash before its twin is unlinked, one that does not check out
  keeps its twin, and the notice afterwards says what was removed and what was left alone.
  Nothing to tick — the rule has already decided which files qualify — and nothing runs on
  its own.

## 0.3.0 — 2026-09-14

- **Find photos by place.** Type a town, an island or a country into the box above the Photos
  grid and the grid, its timeline and the viewer are narrowed to the photos taken there. Where a
  photo was taken is read once out of the backed-up file itself — the GPS tag a phone writes
  into a JPEG, a HEIC, an MP4 or a QuickTime movie — so it works for everything on disk and asks
  Google for nothing. Six in ten of the JPEGs in the library this was built against carry one,
  nearly every HEIC, four in ten of the videos; a phone with its location off wrote nothing, and
  those photos are not found this way. The name is turned into an area by one query to
  OpenStreetMap, the only server gpb talks to besides Google, sent the name and nothing else;
  the answer is remembered so a name is asked once. `lookup_url` under `[places]` points it at a
  Nominatim of your own, or at nothing to have no search.
- **The files are read by a sweep that starts with the daemon**, one at a time, because on a
  cold disk each is a tenth of a second and there are a hundred thousand of them: the first
  sweep takes hours, the page says how far it has got until it is done, and a photo downloaded
  tonight is read as it lands. The database gained the two coordinates and the date each file
  was read, and a table of the places asked about.
- **`gpb duplicates` removes the written-off copies.** 0.2.3 and 0.2.4 stopped asking about a
  write-off whose photo is still backed up under another key, but the smaller or identical file
  stayed on the disk, and they add up — 164 in the library this was built against, 1.0 GB. The new
  command lists those files with the copy each duplicates, and `--delete` removes them, one at a
  time, after re-reading the copy that stays and checking it still hashes to what was recorded;
  a kept copy that cannot be verified keeps its twin. The row goes with the file, so the grid does
  not keep a grey cell for it. It is the only thing in gpb that deletes, it runs only when asked,
  and the daemon never runs it on its own.
- **The place sweep no longer spins on a file it cannot open.** It stops when a batch records
  nothing and tries again on the hour, instead of going round on the same file.

## 0.2.4 — 2026-09-14

- **A smaller re-encode of a photo still there is a copy too.** 0.2.3 left a write-off out of
  review when its bytes were still held under another key, and the queue still showed the
  same pictures: the second key carried the same shot at a smaller size, so the bytes differed
  while the photo did not. Nothing was uploaded to make that happen — the photos have been in
  Google Photos for ten years; the extra keys turned up in Google's own listing weeks into the
  backup and were gone again within days, and what Google was doing there is not known. A
  write-off with the same file name and the same capture second as a photo still there, where
  the copy that stayed is at least as large, is now a copy as well — 60 more in this library,
  and in every one of them the larger file was the one Google kept. Nothing is deleted by any
  of this: the larger copy is on Google and on disk exactly where it was, and the smaller one
  stays on disk as well, written off but never removed. The one case still put up for review
  is the opposite one — Google dropping the larger copy and keeping the smaller — because then
  the best copy of the photo exists only in the backup, which is worth knowing rather than
  having waved through. The 60 already waiting are cleared on the first start.

## 0.2.3 — 2026-09-14

- **A photo written off while an identical copy of it is still there is no longer put up for
  review.** Google's listing sometimes carries the same bytes under two keys for a few days
  and then drops one, and each one dropped was reported as a photo Google had lost.
  In this library, 85 of the 300 written off in the first month were byte-for-byte copies of
  photos still on Google and still backed up; a reader checking one found the photo exactly
  where it had always been. Losing one of two identical files is not a loss. The write-off
  itself is unchanged — the file stays, the state and the date it went are recorded — it is
  only not asked about, and the run's log says how many of the items gone were copies. A copy
  that differs at all, even a smaller re-encode of the same shot, still goes to review. The
  77 already waiting are cleared on the first start.

## 0.2.2 — 2026-09-14

- **A cancelled thumbnail request now gives its turn back.** 0.2.1 had the browser let go of
  the pictures a jump along the rail left behind, and it made no difference, because the
  rate limiter had already handed each of those requests a reservation on arrival and a
  cancelled reservation only returns its turn when nobody arrived after it. The abandoned
  screen still cost its seconds — by cancelling instead of by completing. Eighty cancelled
  waits left a fresh request 7.7 s of ghosts to wait behind. Only a handful of requests may
  now hold a reservation at once; the rest wait in a queue where cancelling costs nothing.
- **Only the rows near the viewport ask for their pictures.** The rows mounted a screen above
  and below, so that scrolling never shows a hole, were asking for theirs at the same moment
  — under HTTP/2 all at once — so the screen you landed on was sharing the budget with two
  you could not see. Those rows now wait until they are scrolled towards.

## 0.2.1 — 2026-09-14

- **A jump along the rail lets go of the thumbnails it left behind.** A browser goes on
  loading an image after its cell has left the document, and thumbnails are throttled to a few
  a second because each is a request to Google — so five jumps along the rail queued five
  screens of pictures nobody was looking at ahead of the one they were, and the page took the
  best part of a minute to fill. A row that leaves the document now parks its unfinished
  images, and a cell that comes back asks again. Two things had to follow: a request the
  browser abandoned is no longer answered or logged, and a cell that waited on the same
  thumbnail as one that scrolled away fetches it for itself rather than inheriting the
  cancellation as a grey square.

## 0.2.0 — 2026-09-14

- **The Photos page and every album are one scrolling grid, with the years down the right
  edge.** Ninety-six thousand items at two hundred a page was four hundred and eighty pages
  with nothing but "older page" between them, and a photograph from 2019 was somewhere past the
  three hundredth. Now the page lays the whole grid out from the months and their counts before
  it has fetched a single cell, so the browser's own scrollbar spans the library; months are
  headed, the month you are in floats at the top, and a rail down the right edge carries the
  years — drag along it and the page lands on any month. Only the rows near the window are
  ever in the page. The pictures are fetched once the page stops moving, because every
  thumbnail is one throttled request to Google and a drag across a decade passes thousands of
  them; while it moves you see grey cells and the month's name, which is the trade Google's
  own scrubber makes. A browser without script gets the pages of two hundred it always did.
- **Picking and the viewer follow the grid over cells the browser never fetched.** A
  shift-click range names its two ends and the store fills it in, so a range from January to
  June works whether or not April was ever on screen; "pick all" was already done that way.
  The viewer's arrows step through the whole grid, fetching what they need, and its counter
  says "1 of 96,439" rather than "1 of 200".
- The store gained an index on capture date — every grid was sorting the whole library to show
  two hundred of it.

## 0.1.6 — 2026-09-14

- **The grid's expand button no longer covers a photo's status marks.** Both lived in the
  cell's top-right corner, so hovering a photo that was gone from Google or waiting for review
  hid its own † and ? behind the ⤢. The button now sits in the picture's bottom-right, the one
  corner nothing else uses — the tick has the top-left and the caption the space below.

## 0.1.5 — 2026-09-14

- **A photo Google has lost now opens from its own file.** The review page said those photos
  were safe on disk, and they were — but opening one showed Google's 256-pixel thumbnail
  stretched to fill the viewer, captioned "not backed up yet". The grid decided whether it held
  a file from the item's state being *done*, and writing an item off replaces that state with
  *missing upstream* while leaving the file exactly where it was. Whether a file exists is what
  the recorded path says, so the grid reads that instead: the backed-up mark, the size and the
  viewer's route to the original all come back for the items the page exists to vouch for.

## 0.1.4 — 2026-09-10

- **An album with nothing in it is no longer read as a broken one.** Google answers an empty
  album with the same page as any other — cursor, album record, the lot — and simply nothing
  where the list of items goes, rather than an empty list. Every decoder here is strict on
  purpose, so that read as a failure, and a library that was entirely backed up finished
  `partial` every night with a real album named as unreadable. 0.1.3's drift reports are what
  found it: the payload skeleton beside the position said this page was well formed, and the
  album's own line said Google had listed it that same afternoon as holding nothing.
- **And a walk that lists nothing now has to agree with Google before anything is written off.**
  Reading a page with no items as an empty album would read the same way if Google ever moved
  the items elsewhere in the page — and taken at face value that would empty every album in the
  backup at once. The album listing at the top of every run carries Google's own count, which
  settles it: nothing listed for an album Google calls empty is an empty album, and nothing
  listed for an album Google says holds twenty-four stops the run as drift. The library walk has
  had a rule of this shape since the beginning, for the reason an account is never empty.

## 0.1.3 — 2026-09-10

- **One album that cannot be read no longer costs the whole backup.** A run walks the followed
  albums in order and used to stop at the first one Google answered strangely — so every album
  behind it, and the library timeline behind them all, went unread. Every run, until somebody
  looked at the log. A run now walks on and finishes `partial`, naming what it could not read.
  Nothing is lost by walking on: a listing that failed returns before the step that works out
  what has been deleted, so an album that was not read keeps everything it held.
- **An album Google has stopped listing is no longer asked for.** Following outlives listing —
  nothing clears an album's sync mode when it is deleted or a share is withdrawn — so its id was
  sent on every run for ever and answered with something that was not a listing. The run now
  says which albums those are and that unfollowing them will clear the notice.
- **Two guards, so that this stays a loud failure where it should be.** If *no* album decoded,
  the decoders are wrong rather than the album and the run still fails as `drift`: a run that
  read nothing, reported as a success, would look exactly like an account with no photos in it.
  And if Google's album listing named nothing at all, the run fails rather than treating every
  followed album as deleted — an album missing from a listing of two hundred has gone, while one
  missing from a listing of none says only that the listing came back empty.
- **Drift reports now say what shape arrived.** The error named the position it walked to and
  nothing else, which reads identically whether Google sent `null`, an empty array, an envelope
  with a hole in it, or an array whose slots have moved — four different bugs with four different
  fixes. It now prints a skeleton of the payload beside the position: arity and types only, never
  a value, so it can go in a log without carrying the library with it. The failing album is named
  too, with what Google last said it held and when Google last mentioned it, which is what tells
  a deleted album, an empty one and real protocol drift apart.

## 0.1.2 — 2026-08-14

- **`verify` counts a file before it says it read it.** The progress line was printed between
  incrementing the checked count and hashing the file, so the intact count trailed by exactly
  one and every boundary read "2000 of 96439 files read, 1999 intact". Cosmetic, and it still
  cost something: the first full sweep of the library was read as having found a bad file when
  it had found none. That sweep re-read all 96,439 backed-up files in three hours eight minutes
  and found every one of them intact.

## 0.1.1 — 2026-08-13

- **An image to pull**, [`sodre90/gpb`](https://hub.docker.com/r/sodre90/gpb), linux/amd64 —
  Google ships Chrome for Linux on that architecture and no other. It carries no part of Google
  Chrome: the container downloads Chrome from Google into its own data volume the first time it
  starts, so what is published here is this project and Chrome still reaches you from Google under
  the terms you accept there. 0.1.0 said no image should ever be published; this is the way to
  publish one honestly, and it costs a 110 MB download on the first start and about 430 MB in the
  data directory. The image is smaller for it — 688 MB against 1.3 GB.
- **`gpb verify`**, which re-reads every file the backup calls done and checks it against the
  hash taken while it was written. It is the only thing that reads a finished file again: a run
  notices a file that has *gone*, but one quietly rotted by a failing disk keeps its name, its
  size and its place in the pool. It exits non-zero when it found anything, so a cron entry needs
  no output parsing; `--repair` puts the damaged files back on the work list and deletes nothing.
  An unreadable file — a bad mount, a permissions error — is reported and never requeued.
- **A weekly copy of the database**, `VACUUM INTO /data/state.backup.db`, taken by the daemon.
  The pool can be listed from Google again if it has to be; what was picked, what was reviewed
  and what every run did cannot. It asks the age of the copy on disk rather than counting from a
  timer, so a daemon restarted with every image rebuild still reaches the deadline, and it stages
  under `.part` so last week's copy is never removed before this week's has worked.
- **Docker Compose**, for the reader who has one of those and not systemd. `docker compose up -d
  --build` — a build rather than a pull, because the image carries Google Chrome and is not ours
  to publish. Paths, port and zone come from the environment so a `git pull` leaves them alone,
  and the file sets `container` itself: Docker, unlike Podman, tells the process nothing about
  being supervised, and without it the settings page hides the Restart button.
- **Two installation guides instead of one**, `deploy/compose.md` and `deploy/quadlet.md`, each
  followable end to end. The shared notes — why Google Chrome and not Chromium, the sandbox
  fallback, the stale profile lock — stay in `deploy/README.md`, which is now the chooser.
- **DESIGN.md brought up to date with what was built**: https as an off-by-default setting and
  the reversal of the plain-HTTP recommendation that preceded it, the Restart button and the
  `container` marker, the health check following the scheme, the version constant, Compose, and
  the deployment section rewritten for a reader who does not have the box it was written on.

## 0.1.0 — 2026-08-13

First tagged release, and the first public one. It has been backing up a real library of around
96,000 items across 181 albums since 2026-08-10.

- **Backups.** Daily on a schedule, resuming an interrupted run rather than starting the day
  again. Files land in a pool laid out by capture date with EXIF and GPS untouched and videos
  untranscoded; `<photos>/albums/` is a symlink view of the same pool.
- **Curation.** Follow an album in full, follow only the items you pick, or leave it alone;
  whole-library backup with an optional "taken since" date. Selections live in the database, so
  paging through a ten-thousand-item album keeps them.
- **The pages.** Album list with sorting, favourites and search; per-album grid with click and
  shift-click picking; live progress while a run works; a history of past runs with counts, bytes
  and outcomes; a review queue for items that appeared in a picked album after it was curated.
- **Sessions.** The Google session is warmed on a schedule, and when that is no longer enough you
  sign in through an embedded browser from a phone without touching the server.
- **Home Assistant.** Twelve sensors, two buttons and a library selector arrive over MQTT
  Discovery as one device; the buttons go through the same one-run-at-a-time rule as the pages.
- **https, optionally.** Off by default. A certificate gpb writes for the address you browse to,
  or one you provide; the address follows the setting, and the container's health check follows it
  too, trusting the certificate the config names rather than a trust store that has never heard
  of it.
- **Restart from the settings page**, since the schedule, the limits and encryption are read once
  at startup. Offered only where something would start gpb again.
- **`gpb version`**, and a version line at the head of every start in the log.

Known gaps: no `verify` sweep over what is already on disk, and no scheduled database backup.
