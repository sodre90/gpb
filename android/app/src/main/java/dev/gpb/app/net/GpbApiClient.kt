package dev.gpb.app.net

import dev.gpb.app.data.AddAlbumItemsRequest
import dev.gpb.app.data.AddAlbumItemsResponse
import dev.gpb.app.data.AlbumItemsResponse
import dev.gpb.app.data.AlbumsResponse
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiErrorResponse
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.data.ApiVaultItem
import dev.gpb.app.data.CreateAlbumRequest
import dev.gpb.app.data.FromLibraryRequest
import dev.gpb.app.data.FromLibraryResponse
import dev.gpb.app.data.KeepApartRequest
import dev.gpb.app.data.LoginRequest
import dev.gpb.app.data.LoginResponse
import dev.gpb.app.data.MergePeopleRequest
import dev.gpb.app.data.OkResponse
import dev.gpb.app.data.PatchAlbumRequest
import dev.gpb.app.data.PatchItemRequest
import dev.gpb.app.data.PatchPersonRequest
import dev.gpb.app.data.PatchVaultItemRequest
import dev.gpb.app.data.PeopleResponse
import dev.gpb.app.data.PhotoInfoResponse
import dev.gpb.app.data.PhotoSearchResponse
import dev.gpb.app.data.PhotosResponse
import dev.gpb.app.data.RemovePhotosRequest
import dev.gpb.app.data.ReviewCopiesResponse
import dev.gpb.app.data.ReviewLinkResponse
import dev.gpb.app.data.ReviewResolveRequest
import dev.gpb.app.data.ReviewResolveResponse
import dev.gpb.app.data.ReviewResponse
import dev.gpb.app.data.StatusResponse
import dev.gpb.app.data.SyncResponse
import dev.gpb.app.data.UploadItemsResponse
import dev.gpb.app.data.VaultAlbumAddItemsRequest
import dev.gpb.app.data.VaultAlbumNameRequest
import dev.gpb.app.data.VaultAlbumsResponse
import dev.gpb.app.data.VaultInitRequest
import dev.gpb.app.data.VaultInitResponse
import dev.gpb.app.data.VaultItemsResponse
import dev.gpb.app.data.VaultLockResponse
import dev.gpb.app.data.VaultRecoverRequest
import dev.gpb.app.data.VaultRecoverResponse
import dev.gpb.app.data.VaultSealResponse
import dev.gpb.app.data.VaultStatusResponse
import dev.gpb.app.data.VaultUnlockRequest
import dev.gpb.app.data.VaultUnlockResponse
import dev.gpb.app.data.VaultUploadResponse
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit

class GpbApiException(
    val statusCode: Int,
    override val message: String
) : IOException(message)

data class UploadFileSource(
    val filename: String,
    val mimeType: String,
    val sizeBytes: Long,
    val openStream: () -> InputStream
)

class GpbApiClient(
    val trustManager: TofuTrustManager,
    private val tokenProvider: () -> String?,
    private val baseUrlProvider: () -> String?
) {
    val json: Json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = false
        explicitNulls = false
        coerceInputValues = true // the server is written in Go, where an empty list can arrive as null
    }

    private val authInterceptor = Interceptor { chain ->
        val original = chain.request()
        val token = tokenProvider()
        val baseUrl = baseUrlProvider()?.takeIf { it.isNotBlank() }?.let {
            runCatching { normalizeBaseUrl(it).toHttpUrlOrNull() }.getOrNull()
        }
        val sameOrigin = baseUrl != null && isSameOrigin(original.url, baseUrl)
        val isLoginPath = original.url.encodedPath == "/api/v1/login"
        val req = if (!token.isNullOrBlank() && sameOrigin && !isLoginPath) {
            original.newBuilder()
                .header("Authorization", "Bearer $token")
                .build()
        } else {
            original
        }
        chain.proceed(req)
    }

    private fun isSameOrigin(a: HttpUrl, b: HttpUrl): Boolean =
        a.scheme.equals(b.scheme, ignoreCase = true) &&
            a.host.equals(b.host, ignoreCase = true) &&
            a.port == b.port

    val okHttpClient: OkHttpClient = OkHttpClient.Builder()
        .sslSocketFactory(trustManager.createSslContext().socketFactory, trustManager)
        .hostnameVerifier(trustManager.createHostnameVerifier())
        .addInterceptor(authInterceptor)
        .connectTimeout(20, TimeUnit.SECONDS)
        .readTimeout(15, TimeUnit.MINUTES)
        .writeTimeout(15, TimeUnit.MINUTES)
        .callTimeout(0, TimeUnit.SECONDS)
        .build()

    fun normalizeBaseUrl(raw: String): String {
        val trimmed = raw.trim().trimEnd('/')
        require(trimmed.isNotEmpty()) { "Server URL cannot be empty." }
        val withScheme = if (trimmed.startsWith("http://", true) || trimmed.startsWith("https://", true)) {
            trimmed
        } else {
            "https://$trimmed"
        }
        val parsed = withScheme.toHttpUrlOrNull()
            ?: throw IllegalArgumentException("Invalid server URL: $raw")
        return parsed.newBuilder()
            .encodedPath("/")
            .query(null)
            .fragment(null)
            .build()
            .toString()
            .trimEnd('/')
    }

    fun resolveUrl(pathOrUrl: String, overrideBaseUrl: String? = null): String {
        val base = normalizeBaseUrl(overrideBaseUrl ?: baseUrlProvider().orEmpty())
        if (pathOrUrl.startsWith("http://", true) || pathOrUrl.startsWith("https://", true)) {
            val targetUrl = pathOrUrl.toHttpUrlOrNull()
                ?: throw IllegalArgumentException("Invalid URL: $pathOrUrl")
            val baseUrl = base.toHttpUrlOrNull()
                ?: throw IllegalStateException("No valid server URL configured.")
            if (!isSameOrigin(targetUrl, baseUrl)) {
                throw IllegalArgumentException("Refusing cross-origin URL outside configured server: $pathOrUrl")
            }
            return targetUrl.toString()
        }
        val normalizedPath = if (pathOrUrl.startsWith("/")) pathOrUrl else "/$pathOrUrl"
        return base + normalizedPath
    }

    private fun buildUrl(
        pathSegments: List<String>,
        query: Map<String, String?> = emptyMap(),
        overrideBaseUrl: String? = null
    ): HttpUrl {
        val base = normalizeBaseUrl(overrideBaseUrl ?: baseUrlProvider().orEmpty())
        val builder = base.toHttpUrlOrNull()?.newBuilder()
            ?: throw IllegalStateException("No valid server URL configured.")
        pathSegments.forEach { builder.addPathSegment(it) }
        query.forEach { (k, v) ->
            if (!v.isNullOrBlank()) builder.addQueryParameter(k, v)
        }
        return builder.build()
    }

    private suspend inline fun <reified T> executeJson(
        request: Request
    ): T = withContext(Dispatchers.IO) {
        okHttpClient.newCall(request).execute().use { response ->
            val bodyStr = response.body?.string().orEmpty()
            if (!response.isSuccessful) {
                throw parseError(response.code, bodyStr)
            }
            if (bodyStr.isBlank()) {
                throw GpbApiException(response.code, "Empty response from server.")
            }
            json.decodeFromString<T>(bodyStr)
        }
    }

    private suspend fun executeNoContent(request: Request) = withContext(Dispatchers.IO) {
        okHttpClient.newCall(request).execute().use { response ->
            if (!response.isSuccessful) {
                throw parseError(response.code, response.body?.string().orEmpty())
            }
        }
    }

    private fun parseError(code: Int, bodyStr: String): GpbApiException {
        val msg = try {
            val parsed = json.decodeFromString<ApiErrorResponse>(bodyStr)
            parsed.error.ifBlank { null }
        } catch (_: Exception) {
            null
        } ?: bodyStr.trim().take(240).ifBlank { "HTTP $code" }
        return GpbApiException(code, msg)
    }

    private inline fun <reified T> jsonBody(payload: T) =
        json.encodeToString(payload).toRequestBody(JSON_MEDIA_TYPE)

    // --- Auth & status ---

    suspend fun login(serverUrl: String, password: String): LoginResponse {
        val url = buildUrl(listOf("api", "v1", "login"), overrideBaseUrl = serverUrl)
        val req = Request.Builder()
            .url(url)
            .post(jsonBody(LoginRequest(password)))
            .build()
        return executeJson(req)
    }

    suspend fun logout(): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "logout")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    suspend fun status(): StatusResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "status")))
            .get()
            .build()
        return executeJson(req)
    }

    suspend fun startSync(): SyncResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "sync")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    suspend fun resumeVideos(): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "videos", "resume")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    // --- Photos ---

    suspend fun photos(
        offset: Int = 0,
        limit: Int = 60,
        query: String = "",
        kind: String = "all",
        person: Long? = null
    ): PhotosResponse {
        val url = buildUrl(
            listOf("api", "v1", "photos"),
            mapOf(
                "offset" to offset.toString(),
                "limit" to limit.toString(),
                "q" to query.trim().ifEmpty { null },
                "kind" to kind,
                "person" to person?.toString()
            )
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    /**
     * The closest matches to a description, all in one answer: the index still grows while the server
     * is looking at the library, so a second page could repeat the first.
     */
    suspend fun searchPhotos(find: String, kind: String = "all"): PhotoSearchResponse {
        val url = buildUrl(
            listOf("api", "v1", "photos", "search"),
            mapOf(
                "find" to find.trim(),
                "kind" to kind,
                "limit" to SEARCH_LIMIT.toString()
            )
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    suspend fun photoInfo(mediaKey: String): PhotoInfoResponse {
        val url = buildUrl(listOf("api", "v1", "photos", mediaKey, "info"))
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    // --- People ---

    suspend fun people(includeHidden: Boolean = false): PeopleResponse {
        val url = buildUrl(
            listOf("api", "v1", "people"),
            if (includeHidden) mapOf("hidden" to "1") else emptyMap()
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    suspend fun patchPerson(personId: Long, name: String? = null, hidden: Boolean? = null): ApiPerson {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "people", personId.toString())))
            .patch(jsonBody(PatchPersonRequest(name = name, hidden = hidden)))
            .build()
        return executeJson(req)
    }

    suspend fun mergePeople(survivorId: Long, otherId: Long): ApiPerson {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "people", survivorId.toString(), "merge")))
            .post(jsonBody(MergePeopleRequest(otherId)))
            .build()
        return executeJson(req)
    }

    suspend fun keepPeopleApart(a: Long, b: Long) {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "people", "keep-apart")))
            .post(jsonBody(KeepApartRequest(a, b)))
            .build()
        executeNoContent(req)
    }

    suspend fun removePhotosFromPerson(personId: Long, mediaKeys: List<String>) {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "people", personId.toString(), "remove-photos")))
            .post(jsonBody(RemovePhotosRequest(mediaKeys)))
            .build()
        executeNoContent(req)
    }

    // --- Albums ---

    suspend fun albums(kind: String = "all", query: String = ""): AlbumsResponse {
        val url = buildUrl(
            listOf("api", "v1", "albums"),
            mapOf(
                "kind" to kind,
                "q" to query.trim().ifEmpty { null }
            )
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    suspend fun createAlbum(title: String): ApiAlbum {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums")))
            .post(jsonBody(CreateAlbumRequest(title)))
            .build()
        return executeJson(req)
    }

    suspend fun patchAlbum(
        albumId: String,
        title: String? = null,
        favourite: Boolean? = null,
        syncMode: String? = null
    ): ApiAlbum {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums", albumId)))
            .patch(jsonBody(PatchAlbumRequest(title = title, favourite = favourite, syncMode = syncMode)))
            .build()
        return executeJson(req)
    }

    suspend fun deleteAlbum(albumId: String): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums", albumId)))
            .delete()
            .build()
        return executeJson(req)
    }

    suspend fun albumItems(
        albumId: String,
        offset: Int = 0,
        limit: Int = 60,
        favouritesOnly: Boolean = false
    ): AlbumItemsResponse {
        val url = buildUrl(
            listOf("api", "v1", "albums", albumId, "items"),
            mapOf(
                "offset" to offset.toString(),
                "limit" to limit.toString(),
                "favourites" to if (favouritesOnly) "only" else null
            )
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    suspend fun patchItem(mediaKey: String, favourite: Boolean): ApiItem {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "items", mediaKey)))
            .patch(jsonBody(PatchItemRequest(favourite)))
            .build()
        return executeJson(req)
    }

    suspend fun uploadToLocalAlbum(
        albumId: String,
        files: List<UploadFileSource>,
        onProgress: (fileIndex: Int, fileCount: Int, filename: String, sent: Long, total: Long) -> Unit = { _, _, _, _, _ -> }
    ): UploadItemsResponse = withContext(Dispatchers.IO) {
        val multipart = buildMultipart(
            albumId = null,
            notes = null,
            tags = null,
            files = files,
            onProgress = onProgress
        )
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums", albumId, "upload")))
            .post(multipart)
            .build()
        executeJson(req)
    }

    suspend fun addItemsToLocalAlbum(albumId: String, mediaKeys: List<String>): AddAlbumItemsResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums", albumId, "items")))
            .post(jsonBody(AddAlbumItemsRequest(mediaKeys)))
            .build()
        return executeJson(req)
    }

    suspend fun removeItemFromLocalAlbum(albumId: String, mediaKey: String): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "albums", albumId, "items", mediaKey)))
            .delete()
            .build()
        return executeJson(req)
    }

    // --- Review queue ---

    suspend fun review(): ReviewResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "review")))
            .get()
            .build()
        return executeJson(req)
    }

    suspend fun reviewResolve(decision: String, mediaKeys: List<String>): ReviewResolveResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "review", "resolve")))
            .post(jsonBody(ReviewResolveRequest(decision = decision, mediaKeys = mediaKeys)))
            .build()
        return executeJson(req)
    }

    suspend fun reviewRemoveCopies(): ReviewCopiesResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "review", "copies")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    suspend fun reviewLinkCopies(): ReviewLinkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "review", "link")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    // --- Vault ---

    suspend fun vaultStatus(): VaultStatusResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "status")))
            .get()
            .build()
        return executeJson(req)
    }

    suspend fun vaultInit(passphrase: String, confirm: String): VaultInitResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "init")))
            .post(jsonBody(VaultInitRequest(passphrase, confirm)))
            .build()
        return executeJson(req)
    }

    suspend fun vaultUnlock(passphrase: String): VaultUnlockResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "unlock")))
            .post(jsonBody(VaultUnlockRequest(passphrase)))
            .build()
        return executeJson(req)
    }

    suspend fun vaultLock(): VaultLockResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "lock")))
            .post(EMPTY_JSON_BODY)
            .build()
        return executeJson(req)
    }

    suspend fun vaultRecover(
        recoveryKey: String,
        passphrase: String,
        confirm: String
    ): VaultRecoverResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "recover")))
            .post(jsonBody(VaultRecoverRequest(recoveryKey, passphrase, confirm)))
            .build()
        return executeJson(req)
    }

    suspend fun vaultSeal(
        files: List<UploadFileSource>,
        albumId: String? = null,
        notes: String? = null,
        tags: String? = null,
        onProgress: (fileIndex: Int, fileCount: Int, filename: String, sent: Long, total: Long) -> Unit = { _, _, _, _, _ -> }
    ): VaultSealResponse = withContext(Dispatchers.IO) {
        // streamVaultMultipart reads album_id, notes, tags in order BEFORE file parts.
        val multipart = buildMultipart(albumId, notes, tags, files, onProgress)
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "seal")))
            .post(multipart)
            .build()
        executeJson(req)
    }

    suspend fun vaultUpload(
        files: List<UploadFileSource>,
        albumId: String? = null,
        notes: String? = null,
        tags: String? = null,
        onProgress: (fileIndex: Int, fileCount: Int, filename: String, sent: Long, total: Long) -> Unit = { _, _, _, _, _ -> }
    ): VaultUploadResponse = withContext(Dispatchers.IO) {
        val multipart = buildMultipart(albumId, notes, tags, files, onProgress)
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "upload")))
            .post(multipart)
            .build()
        executeJson(req)
    }

    suspend fun vaultItems(
        query: String = "",
        kind: String = "all",
        tag: String = "",
        albumId: String = "",
        favouritesOnly: Boolean = false
    ): VaultItemsResponse {
        val url = buildUrl(
            listOf("api", "v1", "vault", "items"),
            mapOf(
                "q" to query.trim().ifEmpty { null },
                "kind" to kind.takeIf { it.isNotBlank() && it != "all" },
                "tag" to tag.trim().ifEmpty { null },
                "album_id" to albumId.trim().ifEmpty { null },
                "favourites" to if (favouritesOnly) "only" else null
            )
        )
        val req = Request.Builder().url(url).get().build()
        return executeJson(req)
    }

    suspend fun patchVaultItem(
        itemId: String,
        notes: String? = null,
        tags: List<String>? = null,
        albumIds: List<String>? = null,
        favourite: Boolean? = null
    ): ApiVaultItem {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "items", itemId)))
            .patch(jsonBody(PatchVaultItemRequest(notes = notes, tags = tags, albumIds = albumIds, favourite = favourite)))
            .build()
        return executeJson(req)
    }

    suspend fun deleteVaultItem(itemId: String, unexclude: Boolean = false): OkResponse {
        val url = buildUrl(
            listOf("api", "v1", "vault", "items", itemId),
            if (unexclude) mapOf("unexclude" to "1") else emptyMap()
        )
        val req = Request.Builder().url(url).delete().build()
        return executeJson(req)
    }

    suspend fun vaultAlbums(): VaultAlbumsResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums")))
            .get()
            .build()
        return executeJson(req)
    }

    suspend fun createVaultAlbum(name: String): ApiVaultAlbum {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums")))
            .post(jsonBody(VaultAlbumNameRequest(name)))
            .build()
        return executeJson(req)
    }

    suspend fun patchVaultAlbum(albumId: String, name: String): ApiVaultAlbum {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums", albumId)))
            .patch(jsonBody(VaultAlbumNameRequest(name)))
            .build()
        return executeJson(req)
    }

    suspend fun deleteVaultAlbum(albumId: String): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums", albumId)))
            .delete()
            .build()
        return executeJson(req)
    }

    suspend fun addItemsToVaultAlbum(albumId: String, itemIds: List<String>): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums", albumId, "items")))
            .post(jsonBody(VaultAlbumAddItemsRequest(itemIds)))
            .build()
        return executeJson(req)
    }

    suspend fun removeItemFromVaultAlbum(albumId: String, itemId: String): OkResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "albums", albumId, "items", itemId)))
            .delete()
            .build()
        return executeJson(req)
    }

    suspend fun vaultFromLibrary(
        mediaKey: String,
        mode: String,
        notes: String = "",
        tags: String = "",
        albumId: String = ""
    ): FromLibraryResponse {
        val req = Request.Builder()
            .url(buildUrl(listOf("api", "v1", "vault", "from-library")))
            .post(jsonBody(FromLibraryRequest(mediaKey, mode, notes, tags, albumId)))
            .build()
        return executeJson(req)
    }

    fun openDownloadStream(pathOrUrl: String): Response {
        val req = Request.Builder()
            .url(resolveUrl(pathOrUrl))
            .get()
            .build()
        val response = okHttpClient.newCall(req).execute()
        if (!response.isSuccessful) {
            val errBody = response.body?.string().orEmpty()
            response.close()
            throw parseError(response.code, errBody)
        }
        return response
    }

    private fun buildMultipart(
        albumId: String?,
        notes: String?,
        tags: String?,
        files: List<UploadFileSource>,
        onProgress: (fileIndex: Int, fileCount: Int, filename: String, sent: Long, total: Long) -> Unit
    ): MultipartBody {
        val builder = MultipartBody.Builder().setType(MultipartBody.FORM)
        if (!albumId.isNullOrBlank()) builder.addFormDataPart("album_id", albumId.trim())
        if (!notes.isNullOrBlank()) builder.addFormDataPart("notes", notes.trim())
        if (!tags.isNullOrBlank()) builder.addFormDataPart("tags", tags.trim())

        val count = files.size
        files.forEachIndexed { index, file ->
            val body = ProgressRequestBody(
                mediaType = file.mimeType.toMediaTypeOrNull() ?: "application/octet-stream".toMediaType(),
                totalBytes = file.sizeBytes,
                openStream = file.openStream,
                onProgress = { sent, total ->
                    onProgress(index, count, file.filename, sent, total)
                }
            )
            builder.addFormDataPart("files", file.filename, body)
        }
        return builder.build()
    }

    companion object {
        const val SEARCH_LIMIT = 200
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
        private val EMPTY_JSON_BODY = "{}".toRequestBody(JSON_MEDIA_TYPE)
    }
}
