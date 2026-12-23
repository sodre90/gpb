package dev.gpb.app.net

import okhttp3.MediaType
import okhttp3.RequestBody
import okio.BufferedSink
import java.io.InputStream

/**
 * Streams a file or ContentResolver URI directly into OkHttp in 64 KiB chunks so multi-hundred-MB
 * videos never get buffered in RAM, while emitting live byte progress callbacks.
 */
class ProgressRequestBody(
    private val mediaType: MediaType?,
    private val totalBytes: Long,
    private val openStream: () -> InputStream,
    private val onProgress: (bytesSent: Long, totalBytes: Long) -> Unit,
    private val chunkSize: Int = DEFAULT_CHUNK_SIZE
) : RequestBody() {

    override fun contentType(): MediaType? = mediaType

    override fun contentLength(): Long = if (totalBytes >= 0L) totalBytes else -1L

    override fun isOneShot(): Boolean = true

    override fun writeTo(sink: BufferedSink) {
        val buffer = ByteArray(chunkSize)
        var sent = 0L
        openStream().use { input ->
            while (true) {
                val read = input.read(buffer)
                if (read == -1) break
                sink.write(buffer, 0, read)
                sent += read
                onProgress(sent, totalBytes)
            }
        }
        if (sent == 0L) {
            onProgress(0L, totalBytes)
        }
    }

    companion object {
        const val DEFAULT_CHUNK_SIZE = 64 * 1024
    }
}
