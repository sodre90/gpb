package dev.gpb.app

import dev.gpb.app.net.ProgressRequestBody
import okhttp3.MediaType.Companion.toMediaType
import okio.Buffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream

class ProgressRequestBodyTest {

    @Test
    fun streamsInChunksAndReportsMonotonicProgress() {
        val payload = ByteArray(200_000) { idx -> (idx % 251).toByte() }
        val updates = mutableListOf<Pair<Long, Long>>()

        val body = ProgressRequestBody(
            mediaType = "application/octet-stream".toMediaType(),
            totalBytes = payload.size.toLong(),
            openStream = { ByteArrayInputStream(payload) },
            onProgress = { sent, total -> updates.add(sent to total) },
            chunkSize = 64 * 1024
        )

        val sink = Buffer()
        body.writeTo(sink)

        assertEquals(payload.size.toLong(), body.contentLength())
        assertTrue(body.isOneShot())
        assertArrayEquals(payload, sink.readByteArray())
        // 200,000 bytes at 65,536 byte chunks => 4 progress callbacks.
        assertEquals(4, updates.size)
        assertEquals(65_536L to 200_000L, updates[0])
        assertEquals(131_072L to 200_000L, updates[1])
        assertEquals(196_608L to 200_000L, updates[2])
        assertEquals(200_000L to 200_000L, updates[3])
    }

    @Test
    fun emptyStreamEmitsZeroProgressCallback() {
        val updates = mutableListOf<Pair<Long, Long>>()
        val body = ProgressRequestBody(
            mediaType = null,
            totalBytes = 0L,
            openStream = { ByteArrayInputStream(ByteArray(0)) },
            onProgress = { sent, total -> updates.add(sent to total) }
        )

        val sink = Buffer()
        body.writeTo(sink)

        assertEquals(0L, sink.size)
        assertEquals(listOf(0L to 0L), updates)
    }
}
