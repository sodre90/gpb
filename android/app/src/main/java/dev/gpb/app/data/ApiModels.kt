package dev.gpb.app.data

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

@Serializable
data class ApiErrorResponse(
    val error: String = ""
)

@Serializable
data class LoginRequest(
    val password: String
)

@Serializable
data class LoginResponse(
    val token: String,
    @SerialName("expires_in_seconds") val expiresInSeconds: Int = 0,
    val version: String = ""
)

@Serializable
data class OkResponse(
    val ok: Boolean = false,
    @SerialName("unexclude_error") val unexcludeError: String? = null
)

@Serializable
data class SyncResponse(
    val started: Boolean = false
)

@Serializable
data class GoogleSessionStatus(
    val state: String = "",
    val healthy: Boolean = false,
    @SerialName("last_success") val lastSuccess: String? = null
)

@Serializable
data class BackupStatus(
    val known: Int = 0,
    val done: Int = 0,
    val pending: Int = 0,
    val failed: Int = 0,
    val bytes: Long = 0,
    @SerialName("free_bytes") val freeBytes: Long = 0,
    val percent: Double = 0.0,
    val running: Boolean = false,
    val activity: String = ""
)

@Serializable
data class LastRunStatus(
    val id: Long = 0,
    val outcome: String = "",
    val listed: Int = 0,
    val downloaded: Int = 0,
    val failed: Int = 0,
    val bytes: Long = 0,
    @SerialName("started_at") val startedAt: String = "",
    @SerialName("finished_at") val finishedAt: String? = null,
    val error: String = ""
)

@Serializable
data class VaultStatusSummary(
    val initialized: Boolean = false,
    @SerialName("header_missing") val headerMissing: Boolean = false,
    val unlocked: Boolean = false,
    @SerialName("transport_allowed") val transportAllowed: Boolean = false,
    @SerialName("blob_count") val blobCount: Int = 0,
    @SerialName("inbox_count") val inboxCount: Int = 0,
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0,
    val error: String? = null
)

@Serializable
data class StatusResponse(
    val version: String = "",
    @SerialName("google_session") val googleSession: GoogleSessionStatus = GoogleSessionStatus(),
    val backup: BackupStatus = BackupStatus(),
    @SerialName("review_waiting") val reviewWaiting: Int = 0,
    @SerialName("last_run") val lastRun: LastRunStatus? = null,
    val vault: VaultStatusSummary = VaultStatusSummary()
)

@Serializable
data class ApiItem(
    @SerialName("media_key") val mediaKey: String,
    val filename: String = "",
    @SerialName("captured_at") val capturedAt: String? = null,
    @SerialName("size_bytes") val sizeBytes: Long = 0,
    @SerialName("is_video") val isVideo: Boolean = false,
    val state: String = "",
    @SerialName("is_local") val isLocal: Boolean = false,
    @SerialName("thumb_url") val thumbUrl: String = "",
    @SerialName("image_url") val imageUrl: String? = null
)

@Serializable
data class PhotosResponse(
    val items: List<ApiItem> = emptyList(),
    val total: Int = 0,
    @SerialName("has_more") val hasMore: Boolean = false,
    @SerialName("next_offset") val nextOffset: Int = 0
)

@Serializable
data class ApiAlbum(
    val id: String,
    val title: String = "",
    val kind: String = "",
    @SerialName("sync_mode") val syncMode: String = "none",
    @SerialName("item_count") val itemCount: Int = 0,
    @SerialName("done_count") val doneCount: Int = 0,
    @SerialName("pending_count") val pendingCount: Int = 0,
    val favourite: Boolean = false,
    @SerialName("has_cover") val hasCover: Boolean = false,
    @SerialName("cover_url") val coverUrl: String? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("is_local") val isLocal: Boolean = false
)

@Serializable
data class AlbumsResponse(
    val albums: List<ApiAlbum> = emptyList()
)

@Serializable
data class AlbumItemsResponse(
    val album: ApiAlbum,
    val items: List<ApiItem> = emptyList(),
    val total: Int = 0,
    @SerialName("has_more") val hasMore: Boolean = false,
    @SerialName("next_offset") val nextOffset: Int = 0
)

@Serializable
data class CreateAlbumRequest(
    val title: String
)

@Serializable
data class PatchAlbumRequest(
    val title: String? = null,
    val favourite: Boolean? = null,
    @SerialName("sync_mode") val syncMode: String? = null
)

@Serializable
data class AddAlbumItemsRequest(
    @SerialName("media_keys") val mediaKeys: List<String>
)

@Serializable
data class AddAlbumItemsResponse(
    val added: Int = 0,
    val album: ApiAlbum
)

@Serializable
data class UploadItemsResponse(
    val items: List<ApiItem> = emptyList()
)

// --- Vault models ---

@Serializable
data class VaultStatusResponse(
    val initialized: Boolean = false,
    @SerialName("header_missing") val headerMissing: Boolean = false,
    val unlocked: Boolean = false,
    @SerialName("transport_allowed") val transportAllowed: Boolean = false,
    @SerialName("vault_id_short") val vaultIdShort: String = "",
    @SerialName("blob_count") val blobCount: Int = 0,
    @SerialName("inbox_count") val inboxCount: Int = 0,
    @SerialName("quarantine_count") val quarantineCount: Int = 0,
    @SerialName("auto_lock_seconds") val autoLockSeconds: Int = 0,
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0
)

@Serializable
data class VaultInitRequest(
    val passphrase: String,
    val confirm: String
)

@Serializable
data class VaultInitResponse(
    @SerialName("vault_id") val vaultId: String = "",
    @SerialName("recovery_key") val recoveryKey: String = "",
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0
)

@Serializable
data class VaultUnlockRequest(
    val passphrase: String
)

@Serializable
data class VaultUnlockResponse(
    val unlocked: Boolean = false,
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0,
    @SerialName("item_count") val itemCount: Int = 0,
    val warnings: List<String>? = null
)

@Serializable
data class VaultLockResponse(
    val locked: Boolean = false
)

@Serializable
data class VaultRecoverRequest(
    @SerialName("recovery_key") val recoveryKey: String,
    val passphrase: String,
    val confirm: String
)

@Serializable
data class VaultRecoverResponse(
    val unlocked: Boolean = false,
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0
)

@Serializable
data class SealedItemSummary(
    val id: String,
    val filename: String = "",
    val size: Long = 0,
    @SerialName("has_thumb") val hasThumb: Boolean = false
)

@Serializable
data class VaultSealResponse(
    val sealed: List<SealedItemSummary> = emptyList()
)

@Serializable
data class ApiVaultItem(
    val id: String,
    val filename: String = "",
    val mime: String = "",
    val kind: String = "file",
    val size: Long = 0,
    @SerialName("captured_at") val capturedAt: String? = null,
    @SerialName("added_at") val addedAt: String = "",
    val notes: String? = null,
    val tags: List<String>? = null,
    @SerialName("album_ids") val albumIds: List<String>? = null,
    @SerialName("has_thumb") val hasThumb: Boolean = false,
    @SerialName("source_media_key") val sourceMediaKey: String? = null,
    @SerialName("thumb_url") val thumbUrl: String? = null,
    @SerialName("file_url") val fileUrl: String = "",
    @SerialName("download_url") val downloadUrl: String = ""
)

@Serializable
data class ApiVaultAlbum(
    val id: String,
    val name: String = "",
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("item_count") val itemCount: Int = 0,
    @SerialName("cover_url") val coverUrl: String? = null
)

@Serializable
data class VaultUploadResponse(
    val items: List<ApiVaultItem> = emptyList()
)

@Serializable
data class VaultItemsResponse(
    val items: List<ApiVaultItem> = emptyList(),
    val albums: List<ApiVaultAlbum> = emptyList(),
    @SerialName("remaining_seconds") val remainingSeconds: Int = 0
)

@Serializable
data class PatchVaultItemRequest(
    val notes: String? = null,
    val tags: List<String>? = null,
    @SerialName("album_ids") val albumIds: List<String>? = null
)

@Serializable
data class VaultAlbumsResponse(
    val albums: List<ApiVaultAlbum> = emptyList()
)

@Serializable
data class VaultAlbumNameRequest(
    val name: String
)

@Serializable
data class VaultAlbumAddItemsRequest(
    @SerialName("item_ids") val itemIds: List<String>
)

@Serializable
data class FromLibraryRequest(
    @SerialName("media_key") val mediaKey: String,
    val mode: String,
    val notes: String = "",
    val tags: String = "",
    @SerialName("album_id") val albumId: String = ""
)

@Serializable
data class FromLibraryResponse(
    val ok: Boolean = false,
    @SerialName("item_id") val itemId: String? = null,
    val mode: String? = null,
    @SerialName("removed_keys") val removedKeys: List<String>? = null,
    val notice: String? = null,
    val error: String? = null
)

// --- Review queue models ---

@Serializable
data class ReviewGroup(
    @SerialName("album_id") val albumId: String = "",
    val title: String = "",
    val items: List<ApiItem> = emptyList()
)

@Serializable
data class ReviewCopies(
    val count: Int = 0,
    val bytes: Long = 0,
    @SerialName("size_label") val sizeLabel: String = "0 B",
    val items: List<ApiItem> = emptyList()
)

@Serializable
data class ReviewLinking(
    val photos: Int = 0,
    val separate: Int = 0,
    val bytes: Long = 0,
    @SerialName("size_label") val sizeLabel: String = "0 B",
    val activity: String = ""
)

@Serializable
data class ReviewResponse(
    @SerialName("waiting_count") val waitingCount: Int = 0,
    val new: List<ReviewGroup> = emptyList(),
    val gone: List<ReviewGroup> = emptyList(),
    val copies: ReviewCopies = ReviewCopies(),
    val linking: ReviewLinking = ReviewLinking()
)

@Serializable
data class ReviewResolveRequest(
    val decision: String,
    @SerialName("media_keys") val mediaKeys: List<String>
)

@Serializable
data class ReviewResolveResponse(
    val settled: Int = 0,
    val message: String = ""
)

@Serializable
data class ReviewCopiesResponse(
    val removed: Int = 0,
    val kept: Int = 0,
    @SerialName("bytes_freed") val bytesFreed: Long = 0,
    val message: String = ""
)

@Serializable
data class ReviewLinkResponse(
    val started: Boolean = false,
    val message: String = ""
)
