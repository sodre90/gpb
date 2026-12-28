package dev.gpb.app

import dev.gpb.app.data.AlbumItemsResponse
import dev.gpb.app.data.AlbumsResponse
import dev.gpb.app.data.FromLibraryRequest
import dev.gpb.app.data.FromLibraryResponse
import dev.gpb.app.data.LoginResponse
import dev.gpb.app.data.PeopleResponse
import dev.gpb.app.data.PeopleSuggestion
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.data.PhotoSearchResponse
import dev.gpb.app.data.PhotosResponse
import dev.gpb.app.data.ReviewCopiesResponse
import dev.gpb.app.data.ReviewLinkResponse
import dev.gpb.app.data.ReviewResolveRequest
import dev.gpb.app.data.ReviewResolveResponse
import dev.gpb.app.data.ReviewResponse
import dev.gpb.app.data.StatusResponse
import dev.gpb.app.data.VaultInitResponse
import dev.gpb.app.data.VaultItemsResponse
import dev.gpb.app.data.VaultSealResponse
import dev.gpb.app.data.VaultStatusResponse
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ApiModelsTest {

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = false
        explicitNulls = false
    }

    @Test
    fun parsesLoginAndStatusResponsesFromApiGo() {
        val login = json.decodeFromString<LoginResponse>(
            """{"token":"abc123","expires_in_seconds":604800,"version":"1.8.0"}"""
        )
        assertEquals("abc123", login.token)
        assertEquals(604800, login.expiresInSeconds)
        assertEquals("1.8.0", login.version)

        val status = json.decodeFromString<StatusResponse>(
            """
            {
              "version": "1.8.0",
              "google_session": {"state": "ok", "healthy": true, "last_success": "2026-12-20T10:00:00Z"},
              "backup": {"known": 1000, "done": 950, "pending": 48, "failed": 2, "bytes": 5368709120, "free_bytes": 107374182400, "percent": 95.0, "running": false, "activity": ""},
              "review_waiting": 3,
              "last_run": {"id": 42, "outcome": "complete", "listed": 100, "downloaded": 12, "failed": 0, "bytes": 48000000, "started_at": "2026-12-20T09:50:00Z", "finished_at": "2026-12-20T09:55:00Z", "error": ""},
              "vault": {"initialized": true, "header_missing": false, "unlocked": false, "transport_allowed": true, "blob_count": 18, "inbox_count": 2, "remaining_seconds": 0}
            }
            """.trimIndent()
        )
        assertTrue(status.googleSession.healthy)
        assertEquals(950, status.backup.done)
        assertEquals(95.0, status.backup.percent, 0.001)
        assertEquals(3, status.reviewWaiting)
        assertNotNull(status.lastRun)
        assertEquals(42L, status.lastRun!!.id)
        assertTrue(status.vault.initialized)
        assertEquals(2, status.vault.inboxCount)
    }

    @Test
    fun parsesPhotosAndAlbumsResponsesFromApiGo() {
        val photos = json.decodeFromString<PhotosResponse>(
            """
            {
              "items": [
                {"media_key":"k1","filename":"IMG_001.jpg","captured_at":"2026-11-01T12:00:00Z","size_bytes":2048000,"is_video":false,"state":"downloaded","is_local":false,"thumb_url":"/thumb/k1","image_url":"/image/k1"},
                {"media_key":"local:abc","filename":"clip.mp4","size_bytes":9999999,"is_video":true,"state":"downloaded","is_local":true,"thumb_url":"/thumb/local%3Aabc"}
              ],
              "total": 2,
              "has_more": false,
              "next_offset": 2
            }
            """.trimIndent()
        )
        assertEquals(2, photos.items.size)
        assertEquals("/image/k1", photos.items[0].imageUrl)
        assertTrue(photos.items[1].isVideo)
        assertTrue(photos.items[1].isLocal)
        assertFalse(photos.hasMore)

        val albums = json.decodeFromString<AlbumsResponse>(
            """
            {
              "albums": [
                {"id":"local:trip","title":"Local Trip","kind":"local","sync_mode":"all","item_count":5,"done_count":5,"pending_count":0,"favourite":false,"has_cover":true,"cover_url":"/album/local%3Atrip/cover","created_at":"2026-12-01T08:00:00Z","is_local":true}
              ]
            }
            """.trimIndent()
        )
        assertEquals(1, albums.albums.size)
        assertTrue(albums.albums[0].isLocal)
        assertEquals("/album/local%3Atrip/cover", albums.albums[0].coverUrl)

        val albumItems = json.decodeFromString<AlbumItemsResponse>(
            """
            {
              "album": {"id":"g1","title":"Summer","kind":"album","sync_mode":"picked","item_count":10,"done_count":3,"pending_count":7,"favourite":true,"has_cover":false,"is_local":false},
              "items": [],
              "total": 10,
              "has_more": true,
              "next_offset": 0
            }
            """.trimIndent()
        )
        assertEquals("picked", albumItems.album.syncMode)
        assertTrue(albumItems.album.favourite)
        assertTrue(albumItems.hasMore)
    }

    @Test
    fun aServerThatSaysNothingAboutRecognitionOffersNeither() {
        val old = json.decodeFromString<StatusResponse>("""{"version":"0.6.1"}""")
        assertFalse(old.recognition.search)
        assertFalse(old.recognition.faces)

        val new = json.decodeFromString<StatusResponse>(
            """{"version":"0.7.0","recognition":{"search":true,"faces":false}}"""
        )
        assertTrue(new.recognition.search)
        assertFalse(new.recognition.faces)
    }

    @Test
    fun parsesVideoCooldownAndDefaultsInactiveWhenOmitted() {
        val older = json.decodeFromString<StatusResponse>("""{"version":"0.9.1"}""")
        assertFalse(older.videoCooldown.active)
        assertEquals(null, older.videoCooldown.until)
        assertEquals("", older.videoCooldown.reason)

        val inactive = json.decodeFromString<StatusResponse>(
            """{"version":"0.9.2","video_cooldown":{"active":false}}"""
        )
        assertFalse(inactive.videoCooldown.active)
        assertEquals(null, inactive.videoCooldown.until)
        assertEquals("", inactive.videoCooldown.reason)

        val active = json.decodeFromString<StatusResponse>(
            """{"version":"0.9.2","video_cooldown":{"active":true,"until":"2026-12-29T02:00:00Z","reason":"HTTP 403 restriction"}}"""
        )
        assertTrue(active.videoCooldown.active)
        assertEquals("2026-12-29T02:00:00Z", active.videoCooldown.until)
        assertEquals("HTTP 403 restriction", active.videoCooldown.reason)
    }

    @Test
    fun parsesSearchAndPeopleModels() {
        val found = json.decodeFromString<PhotoSearchResponse>(
            """{"items":[{"media_key":"k1"}],"total":1,"has_more":false,"next_offset":1,"indexed":40,"library":50}"""
        )
        assertEquals("k1", found.items.single().mediaKey)
        assertEquals(40, found.indexed)
        assertEquals(50, found.library)

        val people = json.decodeFromString<PeopleResponse>(
            """
            {
              "people": [{"id":12,"name":"","photos":34,"hidden":false,"cover_url":"/people/12/cover?v=981"}],
              "suggestions": [{"a":{"id":12,"photos":34},"b":{"id":15,"name":"Anna","photos":2,"hidden":false}}],
              "scanned": 60,
              "library": 98616
            }
            """.trimIndent()
        )
        assertEquals("/people/12/cover?v=981", people.people.single().coverUrl)
        assertEquals(34, people.people.single().photos)
        assertEquals("Anna", people.suggestions.single().b.name)
        assertEquals(98616, people.library)
    }

    @Test
    fun mergingKeepsANameOverNoneAndOtherwiseThePersonSeenMore() {
        val often = ApiPerson(id = 1, photos = 30)
        val named = ApiPerson(id = 2, name = "Anna", photos = 3)
        val seldom = ApiPerson(id = 3, name = "Bela", photos = 1)

        assertEquals(named, PeopleSuggestion(often, named).survivor)
        assertEquals(often, PeopleSuggestion(often, named).absorbed)
        assertEquals(named, PeopleSuggestion(seldom, named).survivor)
        assertTrue(PeopleSuggestion(seldom, named).losesAName)
        assertFalse(PeopleSuggestion(often, named).losesAName)
        assertEquals(PeopleSuggestion(often, named).key, PeopleSuggestion(named, often).key)
    }

    @Test
    fun parsesVaultModelsFromApiVaultGo() {
        val vst = json.decodeFromString<VaultStatusResponse>(
            """{"initialized":true,"header_missing":false,"unlocked":true,"transport_allowed":true,"vault_id_short":"abcdef123456","blob_count":4,"inbox_count":1,"quarantine_count":0,"auto_lock_seconds":900,"remaining_seconds":875}"""
        )
        assertEquals("abcdef123456", vst.vaultIdShort)
        assertEquals(875, vst.remainingSeconds)

        val initResp = json.decodeFromString<VaultInitResponse>(
            """{"vault_id":"full-id","recovery_key":"AAAA-BBBB-CCCC","remaining_seconds":900}"""
        )
        assertEquals("AAAA-BBBB-CCCC", initResp.recoveryKey)

        val sealResp = json.decodeFromString<VaultSealResponse>(
            """{"sealed":[{"id":"s1","filename":"sealed.txt","size":14,"has_thumb":false}]}"""
        )
        assertEquals("sealed.txt", sealResp.sealed.first().filename)

        val vItems = json.decodeFromString<VaultItemsResponse>(
            """
            {
              "items": [
                {"id":"v1","filename":"id.jpg","mime":"image/jpeg","kind":"photo","size":1234,"added_at":"2026-12-20T00:00:00Z","notes":"passport","tags":["docs","id"],"album_ids":["va1"],"has_thumb":true,"source_media_key":"gkey","thumb_url":"/vault/thumb/v1","file_url":"/vault/file/v1","download_url":"/vault/file/v1?download=1"}
              ],
              "albums": [
                {"id":"va1","name":"Secret Scans","created_at":"2026-12-20T00:00:00Z","item_count":1,"cover_url":"/vault/thumb/v1"}
              ],
              "remaining_seconds": 850
            }
            """.trimIndent()
        )
        assertEquals("passport", vItems.items[0].notes)
        assertEquals(listOf("docs", "id"), vItems.items[0].tags)
        assertEquals("Secret Scans", vItems.albums[0].name)
        assertEquals(850, vItems.remainingSeconds)

        val reqJson = json.encodeToString(
            FromLibraryRequest(mediaKey = "k1", mode = "move", notes = "priv", tags = "a,b", albumId = "va1")
        )
        assertTrue(reqJson.contains(""""media_key":"k1""""))
        assertTrue(reqJson.contains(""""album_id":"va1""""))

        val fromResp = json.decodeFromString<FromLibraryResponse>(
            """{"ok":true,"item_id":"v2","mode":"move","removed_keys":["k1"],"notice":"Moved."}"""
        )
        assertTrue(fromResp.ok)
        assertEquals(listOf("k1"), fromResp.removedKeys)
    }

    @Test
    fun parsesReviewQueueModelsFromApiGo() {
        val review = json.decodeFromString<ReviewResponse>(
            """
            {
              "waiting_count": 3,
              "new": [
                {
                  "album_id": "lake",
                  "title": "Lake weekend",
                  "items": [
                    {"media_key":"n1","filename":"IMG_1.jpg","size_bytes":2048,"is_video":false,"state":"discovered","is_local":false,"thumb_url":"/thumb/n1"},
                    {"media_key":"n2","filename":"VID_2.mp4","size_bytes":8192,"is_video":true,"state":"discovered","is_local":false,"thumb_url":"/thumb/n2"}
                  ]
                }
              ],
              "gone": [
                {
                  "album_id": "iceland",
                  "title": "Iceland 2024",
                  "items": [
                    {"media_key":"g1","filename":"IMG_3.jpg","size_bytes":4096,"is_video":false,"state":"missing_upstream","is_local":false,"thumb_url":"/thumb/g1","image_url":"/image/g1"}
                  ]
                }
              ],
              "copies": {
                "count": 2,
                "bytes": 1234567,
                "size_label": "1.2 MB",
                "items": [
                  {"media_key":"kept","filename":"IMG_4.jpg","size_bytes":617283,"is_video":false,"state":"downloaded","is_local":false,"thumb_url":"/thumb/kept","image_url":"/image/kept"}
                ]
              },
              "linking": {
                "photos": 5,
                "separate": 6,
                "bytes": 24000000,
                "size_label": "24.0 MB",
                "activity": "sync"
              }
            }
            """.trimIndent()
        )
        assertEquals(3, review.waitingCount)
        assertEquals(1, review.new.size)
        assertEquals("lake", review.new[0].albumId)
        assertEquals(2, review.new[0].items.size)
        assertTrue(review.new[0].items[1].isVideo)
        assertEquals(1, review.gone.size)
        assertEquals("Iceland 2024", review.gone[0].title)
        assertEquals("/image/g1", review.gone[0].items[0].imageUrl)
        assertEquals(2, review.copies.count)
        assertEquals(1234567L, review.copies.bytes)
        assertEquals("1.2 MB", review.copies.sizeLabel)
        assertEquals("kept", review.copies.items[0].mediaKey)
        assertEquals(5, review.linking.photos)
        assertEquals(6, review.linking.separate)
        assertEquals(24000000L, review.linking.bytes)
        assertEquals("24.0 MB", review.linking.sizeLabel)
        assertEquals("sync", review.linking.activity)

        val resolveReq = json.encodeToString(ReviewResolveRequest(decision = "approve", mediaKeys = listOf("n1", "n2")))
        assertTrue(resolveReq.contains(""""decision":"approve""""))
        assertTrue(resolveReq.contains(""""media_keys":["n1","n2"]"""))

        val resolveResp = json.decodeFromString<ReviewResolveResponse>(
            """{"settled":2,"message":"2 items will be backed up on the next run."}"""
        )
        assertEquals(2, resolveResp.settled)

        val copiesResp = json.decodeFromString<ReviewCopiesResponse>(
            """{"removed":2,"kept":0,"bytes_freed":1234567,"message":"2 written-off files removed, 1.2 MB freed."}"""
        )
        assertEquals(2, copiesResp.removed)
        assertEquals(1234567L, copiesResp.bytesFreed)

        val linkResp = json.decodeFromString<ReviewLinkResponse>(
            """{"started":true,"message":"Linking the copies has started."}"""
        )
        assertTrue(linkResp.started)
    }
}
