package dev.gpb.app.net

import android.content.ContentResolver
import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import java.io.File
import java.io.FileOutputStream
import java.io.OutputStream

data class DownloadTarget(
    val urlPath: String,
    val filename: String,
    val mimeType: String? = null,
    val isVideo: Boolean = false
)

data class DownloadProgressState(
    val active: Boolean = false,
    val label: String = "",
    val completed: Int = 0,
    val total: Int = 0,
    val currentFilename: String = "",
    val bytesRead: Long = 0L,
    val totalBytes: Long = -1L,
    val error: String? = null,
    val destinationSummary: String? = null
)

/**
 * Streams downloads from OkHttp straight into MediaStore (API 29+) or public Pictures/Movies/
 * Downloads folders (API 26–28) with constant memory usage and coroutine cancellation.
 */
class MediaDownloader(
    private val context: Context,
    private val apiClient: GpbApiClient
) {
    private val appContext = context.applicationContext
    private val _progress = MutableStateFlow(DownloadProgressState())
    val progress: StateFlow<DownloadProgressState> = _progress.asStateFlow()

    fun dismissProgress() {
        _progress.value = DownloadProgressState()
    }

    suspend fun downloadBatch(
        label: String,
        targets: List<DownloadTarget>,
        subfolder: String
    ): Result<Int> = withContext(Dispatchers.IO) {
        if (targets.isEmpty()) return@withContext Result.success(0)
        var completed = 0
        try {
            _progress.value = DownloadProgressState(
                active = true,
                label = label,
                completed = 0,
                total = targets.size,
                currentFilename = targets.first().filename
            )
            for (target in targets) {
                currentCoroutineContext().ensureActive()
                _progress.value = _progress.value.copy(
                    completed = completed,
                    currentFilename = target.filename,
                    bytesRead = 0L,
                    totalBytes = -1L
                )
                downloadSingleInternal(target, subfolder) { read, total ->
                    _progress.value = _progress.value.copy(
                        bytesRead = read,
                        totalBytes = total
                    )
                }
                completed++
                _progress.value = _progress.value.copy(completed = completed)
            }
            _progress.value = _progress.value.copy(
                active = false,
                completed = completed,
                destinationSummary = "Saved $completed file${if (completed == 1) "" else "s"} to $subfolder"
            )
            Result.success(completed)
        } catch (ce: CancellationException) {
            _progress.value = DownloadProgressState(
                active = false,
                destinationSummary = "Download cancelled ($completed of ${targets.size} saved)."
            )
            throw ce
        } catch (e: Exception) {
            _progress.value = _progress.value.copy(
                active = false,
                error = e.message ?: "Download failed."
            )
            Result.failure(e)
        }
    }

    suspend fun downloadSingle(
        target: DownloadTarget,
        subfolder: String
    ): Result<String> = withContext(Dispatchers.IO) {
        try {
            _progress.value = DownloadProgressState(
                active = true,
                label = "Downloading",
                completed = 0,
                total = 1,
                currentFilename = target.filename
            )
            downloadSingleInternal(target, subfolder) { read, total ->
                _progress.value = _progress.value.copy(
                    bytesRead = read,
                    totalBytes = total
                )
            }
            _progress.value = DownloadProgressState(
                active = false,
                completed = 1,
                total = 1,
                destinationSummary = "Saved ${target.filename} to $subfolder"
            )
            Result.success(target.filename)
        } catch (ce: CancellationException) {
            _progress.value = DownloadProgressState()
            throw ce
        } catch (e: Exception) {
            _progress.value = _progress.value.copy(
                active = false,
                error = e.message ?: "Download failed."
            )
            Result.failure(e)
        }
    }

    private suspend fun downloadSingleInternal(
        target: DownloadTarget,
        subfolder: String,
        onBytes: (read: Long, total: Long) -> Unit
    ) {
        val safeName = sanitizeFilename(target.filename)
        val resolvedMime = resolveMimeType(safeName, target.mimeType, target.isVideo)

        apiClient.openDownloadStream(target.urlPath).use { response ->
            val body = response.body ?: throw GpbApiException(response.code, "Empty download body.")
            val totalLen = body.contentLength()
            val headerMime = response.header("Content-Type")?.substringBefore(';')?.trim()
            val finalMime = headerMime?.takeIf { it.isNotBlank() && it != "application/octet-stream" }
                ?: resolvedMime

            val isImage = finalMime.startsWith("image/")
            val isVideo = finalMime.startsWith("video/")

            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val (collection, baseDir) = when {
                    isImage -> MediaStore.Images.Media.EXTERNAL_CONTENT_URI to Environment.DIRECTORY_PICTURES
                    isVideo -> MediaStore.Video.Media.EXTERNAL_CONTENT_URI to Environment.DIRECTORY_MOVIES
                    else -> MediaStore.Downloads.EXTERNAL_CONTENT_URI to Environment.DIRECTORY_DOWNLOADS
                }
                val relPath = "$baseDir/$subfolder"
                val values = ContentValues().apply {
                    put(MediaStore.MediaColumns.DISPLAY_NAME, safeName)
                    put(MediaStore.MediaColumns.MIME_TYPE, finalMime)
                    put(MediaStore.MediaColumns.RELATIVE_PATH, relPath)
                    put(MediaStore.MediaColumns.IS_PENDING, 1)
                }
                val uri = appContext.contentResolver.insert(collection, values)
                    ?: throw IllegalStateException("Could not create MediaStore entry for $safeName.")
                try {
                    appContext.contentResolver.openOutputStream(uri)?.use { out ->
                        copyWithProgress(body.byteStream(), out, totalLen, onBytes)
                    } ?: throw IllegalStateException("Could not open output stream for $safeName.")
                    values.clear()
                    values.put(MediaStore.MediaColumns.IS_PENDING, 0)
                    appContext.contentResolver.update(uri, values, null, null)
                } catch (e: Exception) {
                    appContext.contentResolver.delete(uri, null, null)
                    throw e
                }
            } else {
                @Suppress("DEPRECATION")
                val rootDir = when {
                    isImage -> Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_PICTURES)
                    isVideo -> Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_MOVIES)
                    else -> Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS)
                }
                val dir = File(rootDir, subfolder).apply { mkdirs() }
                val dest = uniqueFile(dir, safeName)
                try {
                    FileOutputStream(dest).use { out ->
                        copyWithProgress(body.byteStream(), out, totalLen, onBytes)
                    }
                } catch (e: Exception) {
                    dest.delete()
                    throw e
                }
            }
        }
    }

    private suspend fun copyWithProgress(
        input: java.io.InputStream,
        output: OutputStream,
        totalLen: Long,
        onBytes: (Long, Long) -> Unit
    ) {
        val buf = ByteArray(64 * 1024)
        var totalRead = 0L
        while (true) {
            currentCoroutineContext().ensureActive()
            val n = input.read(buf)
            if (n == -1) break
            output.write(buf, 0, n)
            totalRead += n
            onBytes(totalRead, totalLen)
        }
        output.flush()
    }

    private fun uniqueFile(dir: File, name: String): File {
        var candidate = File(dir, name)
        if (!candidate.exists()) return candidate
        val dot = name.lastIndexOf('.')
        val stem = if (dot > 0) name.substring(0, dot) else name
        val ext = if (dot > 0) name.substring(dot) else ""
        var i = 1
        while (candidate.exists()) {
            candidate = File(dir, "${stem}_$i$ext")
            i++
        }
        return candidate
    }

    companion object {
        fun safeFolderName(raw: String, fallback: String = "Album"): String {
            val cleaned = raw.trim()
                .replace(Regex("[\\\\/:*?\"<>|]+"), "_")
                .replace(Regex("\\s+"), " ")
                .trim('.', ' ')
                .take(64)
            return cleaned.ifBlank { fallback }
        }

        fun sanitizeFilename(raw: String): String {
            val base = raw.substringAfterLast('/').substringAfterLast('\\')
                .replace(Regex("[\\u0000-\\u001F\"<>|:*?\\\\]"), "_")
                .trim()
            return base.ifBlank { "file_${System.currentTimeMillis()}" }
        }

        fun resolveMimeType(filename: String, explicit: String?, isVideo: Boolean): String {
            if (!explicit.isNullOrBlank() && explicit != "application/octet-stream") return explicit
            val ext = filename.substringAfterLast('.', "").lowercase()
            if (ext.isNotEmpty()) {
                MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext)?.let { return it }
            }
            return if (isVideo) "video/mp4" else "application/octet-stream"
        }

        fun uploadSourceFromUri(resolver: ContentResolver, uri: Uri): UploadFileSource {
            var displayName: String? = null
            var size = -1L
            resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { cursor ->
                if (cursor.moveToFirst()) {
                    val nameIdx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    val sizeIdx = cursor.getColumnIndex(OpenableColumns.SIZE)
                    if (nameIdx >= 0 && !cursor.isNull(nameIdx)) displayName = cursor.getString(nameIdx)
                    if (sizeIdx >= 0 && !cursor.isNull(sizeIdx)) size = cursor.getLong(sizeIdx)
                }
            }
            val mime = resolver.getType(uri) ?: "application/octet-stream"
            val fallbackExt = MimeTypeMap.getSingleton().getExtensionFromMimeType(mime)?.let { ".$it" } ?: ""
            val filename = sanitizeFilename(displayName ?: "upload_${System.currentTimeMillis()}$fallbackExt")
            return UploadFileSource(
                filename = filename,
                mimeType = mime,
                sizeBytes = size,
                openStream = {
                    resolver.openInputStream(uri)
                        ?: throw IllegalStateException("Could not open selected file: $filename")
                }
            )
        }
    }
}
