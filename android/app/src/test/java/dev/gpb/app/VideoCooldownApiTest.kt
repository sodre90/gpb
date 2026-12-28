package dev.gpb.app

import dev.gpb.app.net.GpbApiException
import dev.gpb.app.ui.screens.formatCooldownUntil
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

class VideoCooldownApiTest {

    private fun withServer(test: suspend ScriptedServer.() -> Unit) {
        ScriptedServer().use { server -> runBlocking { server.test() } }
    }

    @Test
    fun statusDecodesActiveVideoCooldown() = withServer {
        answer = {
            jsonAnswer(
                """
                {
                  "version": "0.9.2",
                  "video_cooldown": {
                    "active": true,
                    "until": "2026-12-29T02:00:00Z",
                    "reason": "HTTP 403 restriction"
                  }
                }
                """.trimIndent()
            )
        }

        val status = client.status()

        assertEquals("/api/v1/status", requests.single().path)
        assertEquals("Bearer session-token", authHeaders.single())
        assertTrue(status.videoCooldown.active)
        assertEquals("2026-12-29T02:00:00Z", status.videoCooldown.until)
        assertEquals("HTTP 403 restriction", status.videoCooldown.reason)
    }

    @Test
    fun resumeVideosPostsWithBearerAuthAndDecodesOk() = withServer {
        answer = { jsonAnswer("""{"ok":true}""") }

        val resp = client.resumeVideos()

        assertTrue(resp.ok)
        assertEquals(Seen("POST", "/api/v1/videos/resume", "{}"), requests.single())
        assertEquals("Bearer session-token", authHeaders.single())
    }

    @Test
    fun resumeVideosPropagatesApiExceptionOnError() = withServer {
        answer = { errorAnswer(500, "could not clear the video cooldown") }

        try {
            client.resumeVideos()
            fail("Expected GpbApiException")
        } catch (e: GpbApiException) {
            assertEquals(500, e.statusCode)
            assertEquals("could not clear the video cooldown", e.message)
        }
    }

    @Test
    fun formatCooldownUntilFallsBackToLaterForMissingOrMalformedInput() {
        assertEquals("later", formatCooldownUntil(null))
        assertEquals("later", formatCooldownUntil(""))
        assertEquals("later", formatCooldownUntil("   "))
        assertEquals("later", formatCooldownUntil("not-a-timestamp"))

        val formatted = formatCooldownUntil("2026-12-29T02:00:00Z")
        assertNotEquals("later", formatted)
        assertNotEquals("2026-12-29T02:00:00Z", formatted)
    }
}
