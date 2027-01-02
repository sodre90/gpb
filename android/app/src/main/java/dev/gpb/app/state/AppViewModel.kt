package dev.gpb.app.state

import android.content.Context
import android.net.Uri
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import dev.gpb.app.GpbApp
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.data.ApiVaultItem
import dev.gpb.app.data.PinnedCertificate
import dev.gpb.app.data.ReviewResponse
import dev.gpb.app.data.StatusResponse
import dev.gpb.app.data.VaultStatusResponse
import dev.gpb.app.data.VideoCooldownStatus
import dev.gpb.app.net.CertificateInfo
import dev.gpb.app.net.DownloadProgressState
import dev.gpb.app.net.DownloadTarget
import dev.gpb.app.net.GpbApiException
import dev.gpb.app.net.MediaDownloader
import dev.gpb.app.net.TofuTrustManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class MainTab(val label: String) {
    Photos("Photos"),
    Albums("Albums"),
    Vault("Vault"),
    Home("Home"),
    Settings("Settings")
}

data class CertPromptState(
    val info: CertificateInfo,
    val certChanged: Boolean,
    val pinnedSha256: String?,
    val retryAction: () -> Unit
)

data class UploadProgressState(
    val active: Boolean = false,
    val title: String = "",
    val fileIndex: Int = 0,
    val fileCount: Int = 0,
    val filename: String = "",
    val bytesSent: Long = 0L,
    val totalBytes: Long = -1L
)

/** What a list of photos was asked for with, so a new list can start at its top. */
data class PhotosListing(val query: String = "", val kind: String = "all")

data class UiState(
    val isAuthenticated: Boolean = false,
    val isCheckingSession: Boolean = true,
    val serverUrl: String = "",
    val loginLoading: Boolean = false,
    val loginError: String? = null,
    val activeTab: MainTab = MainTab.Photos,

    // Dashboard status
    val status: StatusResponse? = null,
    val statusLoading: Boolean = false,
    val syncStarting: Boolean = false,
    val resumingVideos: Boolean = false,

    // Review queue
    val reviewOpen: Boolean = false,
    val review: ReviewResponse? = null,
    val reviewLoading: Boolean = false,
    val reviewBusy: Boolean = false,

    // Photos
    val photos: List<ApiItem> = emptyList(),
    val photosTotal: Int = 0,
    val photosHasMore: Boolean = false,
    val photosNextOffset: Int = 0,
    val photosQuery: String = "",
    val photosKind: String = "all",
    val photosShown: PhotosListing = PhotosListing(),
    val photosLoading: Boolean = false,
    val photosLoadingMore: Boolean = false,
    val photosRefreshing: Boolean = false,

    // Albums
    val albums: List<ApiAlbum> = emptyList(),
    val localAlbums: List<ApiAlbum> = emptyList(),
    val albumsFilter: String = "all",
    val albumsQuery: String = "",
    val albumsLoading: Boolean = false,

    // Album detail
    val activeAlbum: ApiAlbum? = null,
    val albumItems: List<ApiItem> = emptyList(),
    val albumItemsTotal: Int = 0,
    val albumItemsHasMore: Boolean = false,
    val albumItemsNextOffset: Int = 0,
    val albumItemsLoading: Boolean = false,
    val albumItemsLoadingMore: Boolean = false,
    val albumFavouritesOnly: Boolean = false,

    // Vault
    val vaultStatus: VaultStatusResponse? = null,
    val vaultLoading: Boolean = false,
    val vaultAuthLoading: Boolean = false,
    val vaultError: String? = null,
    val vaultRemainingSeconds: Int = 0,
    val vaultItems: List<ApiVaultItem> = emptyList(),
    val vaultAlbums: List<ApiVaultAlbum> = emptyList(),
    val vaultKindFilter: String = "all",
    val vaultQuery: String = "",
    val vaultSelectedAlbumId: String? = null,
    val vaultFavouritesOnly: Boolean = false,
    val vaultWarnings: List<String> = emptyList(),
    val recoveryKeyToShow: String? = null,

    // Settings
    val pinnedCerts: List<PinnedCertificate> = emptyList(),
    val lockVaultOnBackground: Boolean = true,
    val flagSecureEnabled: Boolean = true,

    // Transient UI
    val certPrompt: CertPromptState? = null,
    val uploadProgress: UploadProgressState = UploadProgressState()
)

class AppViewModel(private val app: GpbApp) : ViewModel() {
    private val _state = MutableStateFlow(
        UiState(
            serverUrl = app.secureStore.serverUrl.orEmpty(),
            isAuthenticated = !app.secureStore.sessionToken.isNullOrBlank() && !app.secureStore.serverUrl.isNullOrBlank(),
            pinnedCerts = app.pinStore.all(),
            lockVaultOnBackground = app.secureStore.lockVaultOnBackground,
            flagSecureEnabled = app.secureStore.flagSecureEnabled
        )
    )
    val state: StateFlow<UiState> = _state.asStateFlow()

    val downloadProgress: StateFlow<DownloadProgressState> = app.downloader.progress

    private val _toast = MutableSharedFlow<String>(extraBufferCapacity = 16)
    val toast: SharedFlow<String> = _toast.asSharedFlow()

    val descriptionSearch = DescriptionSearch(app.apiClient, viewModelScope, ::toast, ::handleException)
    val layers = Layers()
    val people = PeopleBrowser(app.apiClient, viewModelScope, ::toast, ::handleException, layers)
    val photoInfo = PhotoInfoLookup(app.apiClient, viewModelScope, ::handleException)

    private var vaultCountdownJob: Job? = null
    private var downloadJob: Job? = null
    private var uploadJob: Job? = null
    private var photosSearchJob: Job? = null
    private var photosLoadJob: Job? = null
    private var albumItemsLoadJob: Job? = null
    private var albumsSearchJob: Job? = null
    private var vaultSearchJob: Job? = null
    private var vaultItemsJob: Job? = null
    @Volatile
    private var suppressNextBgAutoLock: Boolean = false

    init {
        if (_state.value.isAuthenticated) {
            verifySessionAndLoad()
        } else {
            _state.update { it.copy(isCheckingSession = false) }
        }
    }

    private fun toast(message: String) {
        _toast.tryEmit(message)
    }

    private fun handleException(e: Throwable, fallback: String, retryAction: (() -> Unit)? = null) {
        if (e is CancellationException) throw e
        val untrusted = TofuTrustManager.findInCauseChain(e)
        if (untrusted != null) {
            _state.update {
                it.copy(
                    certPrompt = CertPromptState(
                        info = untrusted.certInfo,
                        certChanged = untrusted.certChanged,
                        pinnedSha256 = untrusted.pinnedSha256,
                        retryAction = retryAction ?: {}
                    ),
                    loginLoading = false,
                    vaultAuthLoading = false,
                    photosLoading = false,
                    albumsLoading = false,
                    statusLoading = false,
                    reviewLoading = false,
                    reviewBusy = false,
                    vaultLoading = false
                )
            }
            return
        }
        if (e is GpbApiException && e.statusCode == 401) {
            if (_state.value.isAuthenticated) {
                forceLocalLogout("Your session expired. Please sign in again.")
            }
            return
        }
        toast(e.message?.takeIf { it.isNotBlank() } ?: fallback)
    }

    fun trustAndPinCertificate(prompt: CertPromptState) {
        app.pinStore.put(prompt.info.toPin())
        _state.update {
            it.copy(
                certPrompt = null,
                pinnedCerts = app.pinStore.all(),
                loginError = null
            )
        }
        toast("Pinned certificate for ${prompt.info.host}.")
        prompt.retryAction()
    }

    fun dismissCertPrompt() {
        _state.update { it.copy(certPrompt = null) }
    }

    fun removePin(host: String) {
        app.pinStore.remove(host)
        _state.update { it.copy(pinnedCerts = app.pinStore.all()) }
        toast("Removed pinned certificate for $host.")
    }

    fun updateServerUrl(url: String) {
        _state.update { it.copy(serverUrl = url, loginError = null) }
    }

    fun login(serverUrlRaw: String, password: String) {
        val normalizedUrl = try {
            app.apiClient.normalizeBaseUrl(serverUrlRaw)
        } catch (e: Exception) {
            _state.update { it.copy(loginError = e.message ?: "Invalid server URL.") }
            return
        }
        if (password.isBlank()) {
            _state.update { it.copy(loginError = "Enter your gpb web password.") }
            return
        }
        _state.update { it.copy(serverUrl = normalizedUrl, loginLoading = true, loginError = null) }
        viewModelScope.launch {
            try {
                val resp = app.apiClient.login(normalizedUrl, password)
                app.secureStore.serverUrl = normalizedUrl
                app.secureStore.sessionToken = resp.token
                _state.update {
                    it.copy(
                        isAuthenticated = true,
                        isCheckingSession = false,
                        loginLoading = false,
                        loginError = null,
                        serverUrl = normalizedUrl,
                        pinnedCerts = app.pinStore.all()
                    )
                }
                refreshAll()
            } catch (e: Throwable) {
                val untrusted = TofuTrustManager.findInCauseChain(e)
                if (untrusted != null) {
                    handleException(e, "Certificate verification required.") {
                        login(normalizedUrl, password)
                    }
                } else {
                    _state.update {
                        it.copy(
                            loginLoading = false,
                            loginError = e.message ?: "Could not sign in."
                        )
                    }
                }
            }
        }
    }

    private fun verifySessionAndLoad() {
        viewModelScope.launch {
            _state.update { it.copy(isCheckingSession = true) }
            try {
                val st = app.apiClient.status()
                _state.update {
                    it.copy(
                        isAuthenticated = true,
                        isCheckingSession = false,
                        status = st
                    )
                }
                refreshPhotos(reset = true)
                refreshAlbums()
                refreshLocalAlbums()
                refreshVaultStatus()
            } catch (e: Throwable) {
                val untrusted = TofuTrustManager.findInCauseChain(e)
                if (untrusted != null) {
                    _state.update { it.copy(isCheckingSession = false) }
                    handleException(e, "Certificate changed.") { verifySessionAndLoad() }
                } else if (e is GpbApiException && e.statusCode == 401) {
                    forceLocalLogout(null)
                } else {
                    _state.update { it.copy(isCheckingSession = false) }
                    toast(e.message ?: "Could not reach gpb server.")
                }
            }
        }
    }

    fun logout() {
        viewModelScope.launch {
            try {
                app.apiClient.logout()
            } catch (_: Exception) {
                // Always clear local session even if server is unreachable.
            }
            forceLocalLogout("Signed out.")
        }
    }

    private fun forceLocalLogout(message: String?) {
        listOf(photosSearchJob, photosLoadJob, albumsSearchJob, albumItemsLoadJob, vaultSearchJob, vaultItemsJob)
            .forEach { it?.cancel() }
        clearVaultInMemory()
        descriptionSearch.reset()
        people.reset()
        photoInfo.forget()
        app.secureStore.clearSession()
        app.mediaLoaders.clearVaultMemoryCache()
        viewModelScope.launch { app.mediaLoaders.clearLibraryCaches() }
        _state.update {
            UiState(
                isAuthenticated = false,
                isCheckingSession = false,
                serverUrl = app.secureStore.serverUrl.orEmpty(),
                pinnedCerts = app.pinStore.all(),
                lockVaultOnBackground = app.secureStore.lockVaultOnBackground,
                flagSecureEnabled = app.secureStore.flagSecureEnabled
            )
        }
        if (!message.isNullOrBlank()) toast(message)
    }

    fun selectTab(tab: MainTab) {
        if (tab == MainTab.Vault && _state.value.activeTab == MainTab.Vault && _state.value.vaultSelectedAlbumId != null) {
            selectVaultAlbum(null)
            return
        }
        _state.update { it.copy(activeTab = tab) }
        when (tab) {
            MainTab.Photos -> if (_state.value.photos.isEmpty()) refreshPhotos(reset = true)
            MainTab.Albums -> if (_state.value.albums.isEmpty()) refreshAlbums()
            MainTab.Vault -> refreshVaultStatus()
            MainTab.Home -> refreshStatus()
            MainTab.Settings -> _state.update { it.copy(pinnedCerts = app.pinStore.all()) }
        }
    }

    fun refreshAll() {
        refreshStatus()
        refreshPhotos(reset = true)
        refreshAlbums()
        refreshLocalAlbums()
        refreshVaultStatus()
    }

    // --- Status & Sync ---

    fun refreshStatus() {
        viewModelScope.launch {
            _state.update { it.copy(statusLoading = true) }
            try {
                val st = app.apiClient.status()
                _state.update { it.copy(status = st, statusLoading = false) }
            } catch (e: Throwable) {
                _state.update { it.copy(statusLoading = false) }
                handleException(e, "Could not load status.") { refreshStatus() }
            }
        }
    }

    fun triggerSync() {
        if (_state.value.syncStarting) return
        viewModelScope.launch {
            _state.update { it.copy(syncStarting = true) }
            try {
                app.apiClient.startSync()
                toast("Backup run started.")
                refreshStatus()
            } catch (e: GpbApiException) {
                if (e.statusCode == 409) {
                    toast("A backup run is already in progress.")
                } else {
                    toast(e.message)
                }
            } catch (e: Throwable) {
                handleException(e, "Could not start backup.")
            } finally {
                _state.update { it.copy(syncStarting = false) }
            }
        }
    }

    fun resumeVideos() {
        if (_state.value.resumingVideos) return
        viewModelScope.launch {
            _state.update { it.copy(resumingVideos = true) }
            try {
                app.apiClient.resumeVideos()
                _state.update { state ->
                    state.copy(status = state.status?.copy(videoCooldown = VideoCooldownStatus()))
                }
                toast("Video downloads resumed for the next backup.")
                refreshStatus()
            } catch (e: Throwable) {
                handleException(e, "Could not resume video downloads.") { resumeVideos() }
            } finally {
                _state.update { it.copy(resumingVideos = false) }
            }
        }
    }

    // --- Review queue ---

    fun openReview() {
        _state.update { it.copy(reviewOpen = true) }
        refreshReview()
    }

    fun closeReview() {
        _state.update { it.copy(reviewOpen = false) }
    }

    fun refreshReview() {
        viewModelScope.launch {
            _state.update { it.copy(reviewLoading = true) }
            try {
                val resp = app.apiClient.review()
                _state.update { it.copy(review = resp, reviewLoading = false) }
            } catch (e: Throwable) {
                _state.update { it.copy(reviewLoading = false) }
                handleException(e, "Could not load review queue.") { refreshReview() }
            }
        }
    }

    fun resolveReview(decision: String, mediaKeys: List<String>) {
        if (mediaKeys.isEmpty() || _state.value.reviewBusy) return
        viewModelScope.launch {
            _state.update { it.copy(reviewBusy = true) }
            try {
                val resp = app.apiClient.reviewResolve(decision, mediaKeys)
                if (resp.message.isNotBlank()) toast(resp.message)
                refreshReview()
                refreshStatus()
            } catch (e: Throwable) {
                handleException(e, "Could not resolve review items.") { resolveReview(decision, mediaKeys) }
            } finally {
                _state.update { it.copy(reviewBusy = false) }
            }
        }
    }

    fun removeReviewCopies() {
        if (_state.value.reviewBusy) return
        viewModelScope.launch {
            _state.update { it.copy(reviewBusy = true) }
            try {
                val resp = app.apiClient.reviewRemoveCopies()
                if (resp.message.isNotBlank()) toast(resp.message)
                refreshReview()
                refreshStatus()
            } catch (e: Throwable) {
                handleException(e, "Could not remove duplicate copies.") { removeReviewCopies() }
            } finally {
                _state.update { it.copy(reviewBusy = false) }
            }
        }
    }

    fun linkReviewCopies() {
        if (_state.value.reviewBusy) return
        viewModelScope.launch {
            _state.update { it.copy(reviewBusy = true) }
            try {
                val resp = app.apiClient.reviewLinkCopies()
                if (resp.message.isNotBlank()) toast(resp.message)
                refreshReview()
                refreshStatus()
            } catch (e: GpbApiException) {
                if (e.statusCode == 409) {
                    toast("A run is already in progress.")
                } else {
                    toast(e.message)
                }
                refreshReview()
                refreshStatus()
            } catch (e: Throwable) {
                handleException(e, "Could not start linking copies.") { linkReviewCopies() }
            } finally {
                _state.update { it.copy(reviewBusy = false) }
            }
        }
    }

    // --- Photos ---

    fun setPhotosQuery(query: String) {
        _state.update { it.copy(photosQuery = query) }
        photosSearchJob?.cancel()
        photosSearchJob = viewModelScope.launch {
            delay(320)
            refreshPhotos(reset = true)
        }
    }

    fun setPhotosKind(kind: String) {
        if (kind == _state.value.photosKind) return
        photosSearchJob?.cancel()
        _state.update {
            it.copy(
                photosKind = kind,
                photos = emptyList(),
                photosTotal = 0,
                photosHasMore = false,
                photosNextOffset = 0
            )
        }
        refreshPhotos(reset = true)
    }

    fun refreshPhotos(reset: Boolean = true, pullToRefresh: Boolean = false) {
        val current = _state.value
        val listing = PhotosListing(current.photosQuery, current.photosKind)
        val pageIsLoading = current.photosLoading || current.photosRefreshing || current.photosLoadingMore
        if (!reset && (pageIsLoading || !current.photosHasMore || listing != current.photosShown)) return
        val offset = if (reset) 0 else current.photosNextOffset

        photosLoadJob?.cancel()
        _state.update {
            it.copy(
                photosLoading = reset && !pullToRefresh,
                photosRefreshing = reset && pullToRefresh,
                photosLoadingMore = !reset
            )
        }
        photosLoadJob = viewModelScope.launch {
            try {
                val resp = app.apiClient.photos(
                    offset = offset,
                    limit = 60,
                    query = listing.query,
                    kind = listing.kind
                )
                _state.update { s ->
                    val merged = if (reset) resp.items else (s.photos + resp.items).distinctBy { it.mediaKey }
                    s.copy(
                        photos = merged,
                        photosShown = listing,
                        photosTotal = resp.total,
                        photosHasMore = resp.hasMore,
                        photosNextOffset = resp.nextOffset,
                        photosLoading = false,
                        photosLoadingMore = false,
                        photosRefreshing = false
                    )
                }
            } catch (e: Throwable) {
                ensureActive() // a cancelled request that fails still arrives here with its own error
                _state.update {
                    it.copy(
                        photosLoading = false,
                        photosLoadingMore = false,
                        photosRefreshing = false
                    )
                }
                handleException(e, "Could not load photos.") { refreshPhotos(reset) }
            }
        }
    }

    // --- Albums ---

    fun setAlbumsFilter(filter: String) {
        _state.update { it.copy(albumsFilter = filter) }
        refreshAlbums()
    }

    fun setAlbumsQuery(query: String) {
        _state.update { it.copy(albumsQuery = query) }
        albumsSearchJob?.cancel()
        albumsSearchJob = viewModelScope.launch {
            delay(280)
            refreshAlbums()
        }
    }

    fun refreshAlbums() {
        val s = _state.value
        viewModelScope.launch {
            _state.update { it.copy(albumsLoading = true) }
            try {
                val resp = app.apiClient.albums(kind = s.albumsFilter, query = s.albumsQuery)
                _state.update { it.copy(albums = resp.albums, albumsLoading = false) }
            } catch (e: Throwable) {
                _state.update { it.copy(albumsLoading = false) }
                handleException(e, "Could not load albums.") { refreshAlbums() }
            }
        }
    }

    fun refreshLocalAlbums() {
        viewModelScope.launch {
            try {
                val resp = app.apiClient.albums(kind = "local")
                _state.update { it.copy(localAlbums = resp.albums) }
            } catch (e: Throwable) {
                handleException(e, "Could not load local albums.")
            }
        }
    }

    fun createLocalAlbum(title: String, onCreated: ((ApiAlbum) -> Unit)? = null) {
        val trimmed = title.trim()
        if (trimmed.isEmpty()) {
            toast("Enter an album name.")
            return
        }
        viewModelScope.launch {
            try {
                val created = app.apiClient.createAlbum(trimmed)
                toast("Created local album \"${created.title}\".")
                refreshAlbums()
                refreshLocalAlbums()
                onCreated?.invoke(created)
            } catch (e: Throwable) {
                handleException(e, "Could not create local album.")
            }
        }
    }

    fun renameLocalAlbum(albumId: String, title: String) {
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchAlbum(albumId, title = title.trim())
                _state.update { s ->
                    s.copy(
                        activeAlbum = if (s.activeAlbum?.id == albumId) updated else s.activeAlbum,
                        albums = s.albums.map { if (it.id == albumId) updated else it },
                        localAlbums = s.localAlbums.map { if (it.id == albumId) updated else it }
                    )
                }
                toast("Album renamed to \"${updated.title}\".")
            } catch (e: Throwable) {
                handleException(e, "Could not rename album.")
            }
        }
    }

    fun deleteLocalAlbum(albumId: String, onDeleted: () -> Unit) {
        viewModelScope.launch {
            try {
                app.apiClient.deleteAlbum(albumId)
                _state.update { s ->
                    s.copy(
                        activeAlbum = if (s.activeAlbum?.id == albumId) null else s.activeAlbum,
                        albumItems = if (s.activeAlbum?.id == albumId) emptyList() else s.albumItems,
                        albumFavouritesOnly = if (s.activeAlbum?.id == albumId) false else s.albumFavouritesOnly,
                        albums = s.albums.filterNot { it.id == albumId },
                        localAlbums = s.localAlbums.filterNot { it.id == albumId }
                    )
                }
                toast("Local album deleted. Google Photos items are untouched.")
                refreshLocalAlbums()
                onDeleted()
            } catch (e: Throwable) {
                handleException(e, "Could not delete album.")
            }
        }
    }

    fun toggleAlbumFavourite(album: ApiAlbum) {
        val next = !album.favourite
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchAlbum(album.id, favourite = next)
                _state.update { s ->
                    s.copy(
                        activeAlbum = if (s.activeAlbum?.id == album.id) updated else s.activeAlbum,
                        albums = s.albums.map { if (it.id == album.id) updated else it }
                    )
                }
            } catch (e: Throwable) {
                handleException(e, "Could not update favourite.")
            }
        }
    }

    fun setAlbumSyncMode(albumId: String, syncMode: String) {
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchAlbum(albumId, syncMode = syncMode)
                _state.update { s ->
                    s.copy(
                        activeAlbum = if (s.activeAlbum?.id == albumId) updated else s.activeAlbum,
                        albums = s.albums.map { if (it.id == albumId) updated else it }
                    )
                }
                toast("Backup mode set to $syncMode.")
            } catch (e: Throwable) {
                handleException(e, "Could not update backup mode.")
            }
        }
    }

    fun openAlbum(album: ApiAlbum) {
        _state.update {
            it.copy(
                activeAlbum = album,
                albumItems = emptyList(),
                albumItemsTotal = album.itemCount,
                albumItemsHasMore = false,
                albumItemsNextOffset = 0,
                albumFavouritesOnly = false
            )
        }
        loadAlbumItems(album.id, reset = true)
    }

    fun closeAlbum() {
        albumItemsLoadJob?.cancel()
        _state.update {
            it.copy(
                activeAlbum = null,
                albumItemsLoading = false,
                albumItemsLoadingMore = false,
                albumItems = emptyList(),
                albumItemsTotal = 0,
                albumItemsHasMore = false,
                albumItemsNextOffset = 0,
                albumFavouritesOnly = false
            )
        }
    }

    fun setAlbumFavouritesOnly(only: Boolean) {
        _state.update { it.copy(albumFavouritesOnly = only) }
        val albumId = _state.value.activeAlbum?.id ?: return
        loadAlbumItems(albumId, reset = true)
    }

    fun toggleAlbumItemFavourite(item: ApiItem) {
        val wanted = !item.favourite
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchItem(item.mediaKey, wanted)
                ensureActive()
                _state.update { s ->
                    val drop = s.albumFavouritesOnly && !updated.favourite
                    s.copy(
                        albumItems = if (drop) {
                            s.albumItems.filterNot { it.mediaKey == updated.mediaKey }
                        } else {
                            s.albumItems.map { if (it.mediaKey == updated.mediaKey) updated else it }
                        },
                        albumItemsTotal = if (drop) (s.albumItemsTotal - 1).coerceAtLeast(0) else s.albumItemsTotal,
                        albumItemsNextOffset = if (drop) (s.albumItemsNextOffset - 1).coerceAtLeast(0) else s.albumItemsNextOffset,
                        photos = s.photos.map { if (it.mediaKey == updated.mediaKey) updated else it }
                    )
                }
            } catch (e: Throwable) {
                handleException(e, "Could not update favourite.")
            }
        }
    }

    fun loadAlbumItems(albumId: String, reset: Boolean = true) {
        val current = _state.value
        if (current.activeAlbum?.id != albumId) return
        val pageIsLoading = current.albumItemsLoading || current.albumItemsLoadingMore
        if (!reset && (pageIsLoading || !current.albumItemsHasMore)) return
        val offset = if (reset) 0 else current.albumItemsNextOffset
        val favouritesOnly = current.albumFavouritesOnly

        albumItemsLoadJob?.cancel()
        _state.update { it.copy(albumItemsLoading = reset, albumItemsLoadingMore = !reset) }
        albumItemsLoadJob = viewModelScope.launch {
            try {
                val resp = app.apiClient.albumItems(
                    albumId,
                    offset = offset,
                    limit = 60,
                    favouritesOnly = favouritesOnly
                )
                _state.update { s ->
                    val merged = if (reset) resp.items else (s.albumItems + resp.items).distinctBy { it.mediaKey }
                    s.copy(
                        activeAlbum = resp.album,
                        albumItems = merged,
                        albumItemsTotal = resp.total,
                        albumItemsHasMore = resp.hasMore,
                        albumItemsNextOffset = resp.nextOffset,
                        albumItemsLoading = false,
                        albumItemsLoadingMore = false,
                        albums = s.albums.map { if (it.id == resp.album.id) resp.album else it },
                        localAlbums = s.localAlbums.map { if (it.id == resp.album.id) resp.album else it }
                    )
                }
            } catch (e: Throwable) {
                ensureActive()
                _state.update {
                    it.copy(albumItemsLoading = false, albumItemsLoadingMore = false)
                }
                handleException(e, "Could not load album items.")
            }
        }
    }

    fun addItemsToLocalAlbum(albumId: String, mediaKeys: List<String>) {
        if (mediaKeys.isEmpty()) return
        viewModelScope.launch {
            try {
                val resp = app.apiClient.addItemsToLocalAlbum(albumId, mediaKeys)
                toast("Added ${resp.added} item${if (resp.added == 1) "" else "s"} to \"${resp.album.title}\".")
                _state.update { s ->
                    s.copy(
                        albums = s.albums.map { if (it.id == resp.album.id) resp.album else it },
                        localAlbums = s.localAlbums.map { if (it.id == resp.album.id) resp.album else it },
                        activeAlbum = if (s.activeAlbum?.id == resp.album.id) resp.album else s.activeAlbum
                    )
                }
                if (_state.value.activeAlbum?.id == albumId) {
                    loadAlbumItems(albumId, reset = true)
                }
            } catch (e: Throwable) {
                handleException(e, "Could not add items to local album.")
            }
        }
    }

    fun removeItemFromLocalAlbum(albumId: String, mediaKey: String) {
        viewModelScope.launch {
            try {
                app.apiClient.removeItemFromLocalAlbum(albumId, mediaKey)
                toast("Removed item from local album.")
                loadAlbumItems(albumId, reset = true)
                refreshAlbums()
                refreshLocalAlbums()
            } catch (e: Throwable) {
                handleException(e, "Could not remove item.")
            }
        }
    }

    fun uploadToLocalAlbum(context: Context, albumId: String, uris: List<Uri>) {
        if (uris.isEmpty()) return
        uploadJob?.cancel()
        uploadJob = viewModelScope.launch {
            try {
                val sources = uris.map { MediaDownloader.uploadSourceFromUri(context.contentResolver, it) }
                _state.update {
                    it.copy(
                        uploadProgress = UploadProgressState(
                            active = true,
                            title = "Uploading to album",
                            fileCount = sources.size,
                            filename = sources.first().filename
                        )
                    )
                }
                val resp = app.apiClient.uploadToLocalAlbum(albumId, sources) { idx, count, name, sent, total ->
                    _state.update {
                        it.copy(
                            uploadProgress = UploadProgressState(
                                active = true,
                                title = "Uploading to album",
                                fileIndex = idx,
                                fileCount = count,
                                filename = name,
                                bytesSent = sent,
                                totalBytes = total
                            )
                        )
                    }
                }
                toast("Uploaded ${resp.items.size} item${if (resp.items.size == 1) "" else "s"} to album.")
                loadAlbumItems(albumId, reset = true)
                refreshAlbums()
                refreshLocalAlbums()
                refreshPhotos(reset = true)
            } catch (ce: CancellationException) {
                toast("Upload cancelled.")
                throw ce
            } catch (e: Throwable) {
                handleException(e, "Upload failed.")
            } finally {
                _state.update { it.copy(uploadProgress = UploadProgressState()) }
            }
        }
    }

    fun cancelUpload() {
        uploadJob?.cancel()
        _state.update { it.copy(uploadProgress = UploadProgressState()) }
    }

    // --- Downloads ---

    fun downloadLibraryItem(item: ApiItem) {
        val urlPath = item.imageUrl ?: run {
            toast("This photo is not downloaded on the server yet.")
            return
        }
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            val target = DownloadTarget(
                urlPath = urlPath,
                filename = item.filename.ifBlank { "${item.mediaKey}.${if (item.isVideo) "mp4" else "jpg"}" },
                isVideo = item.isVideo
            )
            app.downloader.downloadSingle(target, subfolder = "gpb").onSuccess {
                toast("Saved $it to device.")
            }
        }
    }

    fun downloadLibraryBatch(items: List<ApiItem>, albumName: String? = null) {
        val downloadable = items.filter { !it.imageUrl.isNullOrBlank() }
        if (downloadable.isEmpty()) {
            toast("No backed-up files are available to download yet.")
            return
        }
        val subfolder = if (albumName.isNullOrBlank()) {
            "gpb"
        } else {
            "gpb/${MediaDownloader.safeFolderName(albumName)}"
        }
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            val targets = downloadable.map { item ->
                DownloadTarget(
                    urlPath = item.imageUrl!!,
                    filename = item.filename.ifBlank { "${item.mediaKey}.${if (item.isVideo) "mp4" else "jpg"}" },
                    isVideo = item.isVideo
                )
            }
            app.downloader.downloadBatch(
                label = if (albumName.isNullOrBlank()) "Downloading selection" else "Downloading $albumName",
                targets = targets,
                subfolder = subfolder
            )
        }
    }

    fun downloadAlbumAll(album: ApiAlbum) {
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            try {
                val allItems = mutableListOf<ApiItem>()
                var offset = 0
                while (true) {
                    val page = app.apiClient.albumItems(album.id, offset = offset, limit = 200)
                    allItems.addAll(page.items)
                    if (!page.hasMore || page.items.isEmpty()) break
                    offset = page.nextOffset
                }
                downloadLibraryBatch(allItems, albumName = album.title)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                handleException(e, "Could not list album items for download.")
            }
        }
    }

    fun downloadAlbumZip(album: ApiAlbum) {
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            val zipName = "${MediaDownloader.safeFolderName(album.title, "album")}.zip"
            app.downloader.downloadSingle(
                DownloadTarget(
                    urlPath = "/api/v1/albums/${Uri.encode(album.id)}/download",
                    filename = zipName,
                    mimeType = "application/zip"
                ),
                subfolder = "gpb"
            )
        }
    }

    fun downloadVaultItem(item: ApiVaultItem) {
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            app.downloader.downloadSingle(
                DownloadTarget(
                    urlPath = item.downloadUrl,
                    filename = item.filename,
                    mimeType = item.mime,
                    isVideo = item.kind == "video"
                ),
                subfolder = "gpb-vault"
            )
        }
    }

    fun downloadVaultBatch(items: List<ApiVaultItem>, albumName: String? = null) {
        if (items.isEmpty()) return
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            performVaultBatchDownload(items, albumName)
        }
    }

    fun downloadVaultAlbumAll(album: ApiVaultAlbum) {
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            try {
                val resp = app.apiClient.vaultItems(albumId = album.id)
                if (resp.items.isEmpty()) {
                    toast("This vault album has no items to download.")
                    return@launch
                }
                performVaultBatchDownload(resp.items, album.name)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                handleException(e, "Could not list vault album items for download.")
            }
        }
    }

    private suspend fun performVaultBatchDownload(items: List<ApiVaultItem>, albumName: String?) {
        val subfolder = if (albumName.isNullOrBlank()) {
            "gpb-vault"
        } else {
            "gpb-vault/${MediaDownloader.safeFolderName(albumName)}"
        }
        val targets = items.map { item ->
            DownloadTarget(
                urlPath = item.downloadUrl,
                filename = item.filename,
                mimeType = item.mime,
                isVideo = item.kind == "video"
            )
        }
        app.downloader.downloadBatch(
            label = if (albumName.isNullOrBlank()) "Downloading vault files" else "Downloading $albumName",
            targets = targets,
            subfolder = subfolder
        )
    }

    fun downloadVaultAlbumZip(album: ApiVaultAlbum) {
        downloadJob?.cancel()
        downloadJob = viewModelScope.launch {
            val zipName = "${MediaDownloader.safeFolderName(album.name, "vault-album")}.zip"
            app.downloader.downloadSingle(
                DownloadTarget(
                    urlPath = "/api/v1/vault/albums/${Uri.encode(album.id)}/download",
                    filename = zipName,
                    mimeType = "application/zip"
                ),
                subfolder = "gpb-vault"
            )
        }
    }

    fun cancelDownload() {
        downloadJob?.cancel()
        downloadJob = null
        app.downloader.dismissProgress()
    }

    fun dismissDownloadProgress() {
        app.downloader.dismissProgress()
    }

    // --- Vault ---

    fun refreshVaultStatus() {
        viewModelScope.launch {
            _state.update { it.copy(vaultLoading = true, vaultError = null) }
            try {
                val st = app.apiClient.vaultStatus()
                _state.update {
                    it.copy(
                        vaultStatus = st,
                        vaultLoading = false,
                        vaultRemainingSeconds = if (st.unlocked) st.remainingSeconds else 0
                    )
                }
                if (st.unlocked) {
                    startVaultCountdown(st.remainingSeconds)
                    refreshVaultItems()
                } else {
                    clearVaultInMemory()
                }
            } catch (e: Throwable) {
                _state.update { it.copy(vaultLoading = false) }
                handleException(e, "Could not load vault status.") { refreshVaultStatus() }
            }
        }
    }

    fun initVault(passphrase: String, confirm: String) {
        if (passphrase.length < 12) {
            _state.update { it.copy(vaultError = "Passphrase must be at least 12 characters.") }
            return
        }
        if (passphrase != confirm) {
            _state.update { it.copy(vaultError = "Passphrases do not match.") }
            return
        }
        viewModelScope.launch {
            _state.update { it.copy(vaultAuthLoading = true, vaultError = null) }
            try {
                val resp = app.apiClient.vaultInit(passphrase, confirm)
                _state.update {
                    it.copy(
                        vaultAuthLoading = false,
                        recoveryKeyToShow = resp.recoveryKey,
                        vaultRemainingSeconds = resp.remainingSeconds
                    )
                }
                startVaultCountdown(resp.remainingSeconds)
                refreshVaultStatus()
            } catch (e: Throwable) {
                _state.update { it.copy(vaultAuthLoading = false, vaultError = e.message) }
            }
        }
    }

    fun acknowledgeRecoveryKey() {
        _state.update { it.copy(recoveryKeyToShow = null) }
    }

    fun unlockVault(passphrase: String) {
        if (passphrase.isBlank()) {
            _state.update { it.copy(vaultError = "Enter your vault passphrase.") }
            return
        }
        viewModelScope.launch {
            _state.update { it.copy(vaultAuthLoading = true, vaultError = null) }
            try {
                val resp = app.apiClient.vaultUnlock(passphrase)
                _state.update {
                    it.copy(
                        vaultAuthLoading = false,
                        vaultError = null,
                        vaultRemainingSeconds = resp.remainingSeconds,
                        vaultWarnings = resp.warnings.orEmpty(),
                        vaultStatus = it.vaultStatus?.copy(unlocked = true, remainingSeconds = resp.remainingSeconds)
                    )
                }
                startVaultCountdown(resp.remainingSeconds)
                refreshVaultItems()
            } catch (e: Throwable) {
                _state.update { it.copy(vaultAuthLoading = false, vaultError = e.message) }
            }
        }
    }

    fun recoverVault(recoveryKey: String, passphrase: String, confirm: String, onDone: () -> Unit) {
        if (passphrase.length < 12) {
            _state.update { it.copy(vaultError = "New passphrase must be at least 12 characters.") }
            return
        }
        if (passphrase != confirm) {
            _state.update { it.copy(vaultError = "Passphrases do not match.") }
            return
        }
        viewModelScope.launch {
            _state.update { it.copy(vaultAuthLoading = true, vaultError = null) }
            try {
                val resp = app.apiClient.vaultRecover(recoveryKey.trim(), passphrase, confirm)
                _state.update {
                    it.copy(
                        vaultAuthLoading = false,
                        vaultError = null,
                        vaultRemainingSeconds = resp.remainingSeconds,
                        vaultStatus = it.vaultStatus?.copy(unlocked = true, remainingSeconds = resp.remainingSeconds)
                    )
                }
                startVaultCountdown(resp.remainingSeconds)
                refreshVaultItems()
                toast("Vault passphrase reset and unlocked.")
                onDone()
            } catch (e: Throwable) {
                _state.update { it.copy(vaultAuthLoading = false, vaultError = e.message) }
            }
        }
    }

    fun lockVault(silent: Boolean = false) {
        val wasUnlocked = _state.value.vaultStatus?.unlocked == true || _state.value.vaultItems.isNotEmpty()
        clearVaultInMemory()
        viewModelScope.launch {
            try {
                app.apiClient.vaultLock()
            } catch (_: Exception) {
                // Best effort; local decrypted state is already wiped.
            }
            if (!silent && wasUnlocked) {
                toast("Vault locked.")
            }
            try {
                val st = app.apiClient.vaultStatus()
                _state.update { it.copy(vaultStatus = st.copy(unlocked = false, remainingSeconds = 0)) }
            } catch (_: Exception) {
            }
        }
    }

    fun suppressNextBackgroundAutoLock() {
        suppressNextBgAutoLock = true
    }

    fun clearBackgroundAutoLockSuppression() {
        suppressNextBgAutoLock = false
    }

    fun onAppBackgrounded() {
        if (suppressNextBgAutoLock) {
            suppressNextBgAutoLock = false
            return
        }
        // Always purge decrypted thumbnails from RAM when leaving the foreground.
        app.mediaLoaders.clearVaultMemoryCache()
        if (app.secureStore.lockVaultOnBackground &&
            (_state.value.vaultStatus?.unlocked == true || _state.value.recoveryKeyToShow != null)
        ) {
            lockVault(silent = true)
        }
    }

    private fun clearVaultInMemory() {
        vaultCountdownJob?.cancel()
        vaultCountdownJob = null
        vaultSearchJob?.cancel()
        vaultSearchJob = null
        vaultItemsJob?.cancel()
        vaultItemsJob = null
        app.mediaLoaders.clearVaultMemoryCache()
        _state.update {
            it.copy(
                vaultItems = emptyList(),
                vaultAlbums = emptyList(),
                vaultSelectedAlbumId = null,
                vaultFavouritesOnly = false,
                vaultLoading = false,
                vaultQuery = "",
                vaultKindFilter = "all",
                vaultRemainingSeconds = 0,
                vaultWarnings = emptyList(),
                recoveryKeyToShow = null,
                vaultStatus = it.vaultStatus?.copy(unlocked = false, remainingSeconds = 0)
            )
        }
    }

    private fun startVaultCountdown(seconds: Int) {
        vaultCountdownJob?.cancel()
        if (seconds <= 0) return
        _state.update { it.copy(vaultRemainingSeconds = seconds) }
        vaultCountdownJob = viewModelScope.launch {
            var remaining = seconds
            while (remaining > 0) {
                delay(1000)
                remaining--
                _state.update { it.copy(vaultRemainingSeconds = remaining) }
            }
            clearVaultInMemory()
            toast("Vault auto-locked.")
        }
    }

    fun setVaultKindFilter(kind: String) {
        _state.update { it.copy(vaultKindFilter = kind) }
        refreshVaultItems()
    }

    fun setVaultQuery(query: String) {
        _state.update { it.copy(vaultQuery = query) }
        vaultSearchJob?.cancel()
        vaultSearchJob = viewModelScope.launch {
            delay(280)
            refreshVaultItems()
        }
    }

    fun setVaultFavouritesOnly(only: Boolean) {
        _state.update { it.copy(vaultFavouritesOnly = only) }
        refreshVaultItems()
    }

    fun toggleVaultItemFavourite(item: ApiVaultItem) {
        val wanted = !item.favourite
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchVaultItem(item.id, favourite = wanted)
                ensureActive()
                _state.update { s ->
                    val drop = s.vaultFavouritesOnly && !updated.favourite
                    s.copy(
                        vaultItems = if (drop) {
                            s.vaultItems.filterNot { it.id == updated.id }
                        } else {
                            s.vaultItems.map { if (it.id == updated.id) updated else it }
                        }
                    )
                }
            } catch (e: Throwable) {
                handleException(e, "Could not update favourite.")
            }
        }
    }

    fun selectVaultAlbum(albumId: String?) {
        vaultSearchJob?.cancel()
        vaultItemsJob?.cancel()
        _state.update {
            it.copy(
                vaultSelectedAlbumId = albumId,
                vaultFavouritesOnly = false,
                vaultItems = emptyList(),
                vaultLoading = true,
                vaultQuery = "",
                vaultKindFilter = "all"
            )
        }
        refreshVaultItems()
    }

    fun refreshVaultItems() {
        vaultItemsJob?.cancel()
        val s = _state.value
        val requestAlbumId = s.vaultSelectedAlbumId
        val favouritesOnly = s.vaultFavouritesOnly
        _state.update { it.copy(vaultLoading = true) }
        vaultItemsJob = viewModelScope.launch {
            try {
                val resp = app.apiClient.vaultItems(
                    query = s.vaultQuery,
                    kind = s.vaultKindFilter,
                    albumId = requestAlbumId.orEmpty(),
                    favouritesOnly = favouritesOnly
                )
                ensureActive()
                if (requestAlbumId != null && resp.albums.none { it.id == requestAlbumId }) {
                    _state.update {
                        it.copy(
                            vaultSelectedAlbumId = null,
                            vaultFavouritesOnly = false,
                            vaultItems = emptyList(),
                            vaultAlbums = resp.albums,
                            vaultQuery = "",
                            vaultKindFilter = "all",
                            vaultLoading = true,
                            vaultRemainingSeconds = resp.remainingSeconds,
                            vaultStatus = it.vaultStatus?.copy(
                                unlocked = true,
                                remainingSeconds = resp.remainingSeconds
                            )
                        )
                    }
                    refreshVaultItems()
                    return@launch
                }
                _state.update {
                    it.copy(
                        vaultItems = resp.items,
                        vaultAlbums = resp.albums,
                        vaultRemainingSeconds = resp.remainingSeconds,
                        vaultLoading = false,
                        vaultStatus = it.vaultStatus?.copy(
                            unlocked = true,
                            remainingSeconds = resp.remainingSeconds
                        )
                    )
                }
                startVaultCountdown(resp.remainingSeconds)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: GpbApiException) {
                ensureActive()
                _state.update { it.copy(vaultLoading = false) }
                if (e.statusCode == 403) {
                    clearVaultInMemory()
                    toast("Vault is locked.")
                } else {
                    toast(e.message)
                }
            } catch (e: Throwable) {
                ensureActive()
                _state.update { it.copy(vaultLoading = false) }
                handleException(e, "Could not load vault items.")
            }
        }
    }

    fun sealFilesToVault(
        context: Context,
        uris: List<Uri>,
        albumId: String? = null,
        notes: String? = null,
        tags: String? = null,
        onComplete: (() -> Unit)? = null
    ) {
        if (uris.isEmpty()) return
        uploadJob?.cancel()
        uploadJob = viewModelScope.launch {
            try {
                val sources = uris.map { MediaDownloader.uploadSourceFromUri(context.contentResolver, it) }
                _state.update {
                    it.copy(
                        uploadProgress = UploadProgressState(
                            active = true,
                            title = "Sealing into Vault",
                            fileCount = sources.size,
                            filename = sources.first().filename
                        )
                    )
                }
                val resp = app.apiClient.vaultSeal(
                    files = sources,
                    albumId = albumId,
                    notes = notes,
                    tags = tags
                ) { idx, count, name, sent, total ->
                    _state.update {
                        it.copy(
                            uploadProgress = UploadProgressState(
                                active = true,
                                title = "Sealing into Vault",
                                fileIndex = idx,
                                fileCount = count,
                                filename = name,
                                bytesSent = sent,
                                totalBytes = total
                            )
                        )
                    }
                }
                toast("Sealed ${resp.sealed.size} item${if (resp.sealed.size == 1) "" else "s"} into Vault.")
                refreshVaultStatus()
                onComplete?.invoke()
            } catch (ce: CancellationException) {
                toast("Seal cancelled.")
                throw ce
            } catch (e: Throwable) {
                handleException(e, "Could not seal files into Vault.")
            } finally {
                _state.update { it.copy(uploadProgress = UploadProgressState()) }
            }
        }
    }

    fun uploadFilesToVault(
        context: Context,
        uris: List<Uri>,
        albumId: String? = null,
        notes: String? = null,
        tags: String? = null,
        onComplete: (() -> Unit)? = null
    ) {
        if (uris.isEmpty()) return
        uploadJob?.cancel()
        uploadJob = viewModelScope.launch {
            try {
                val sources = uris.map { MediaDownloader.uploadSourceFromUri(context.contentResolver, it) }
                _state.update {
                    it.copy(
                        uploadProgress = UploadProgressState(
                            active = true,
                            title = "Encrypting into Vault",
                            fileCount = sources.size,
                            filename = sources.first().filename
                        )
                    )
                }
                val resp = app.apiClient.vaultUpload(
                    files = sources,
                    albumId = albumId,
                    notes = notes,
                    tags = tags
                ) { idx, count, name, sent, total ->
                    _state.update {
                        it.copy(
                            uploadProgress = UploadProgressState(
                                active = true,
                                title = "Encrypting into Vault",
                                fileIndex = idx,
                                fileCount = count,
                                filename = name,
                                bytesSent = sent,
                                totalBytes = total
                            )
                        )
                    }
                }
                toast("Added ${resp.items.size} item${if (resp.items.size == 1) "" else "s"} to Vault.")
                refreshVaultItems()
                onComplete?.invoke()
            } catch (ce: CancellationException) {
                toast("Vault upload cancelled.")
                throw ce
            } catch (e: Throwable) {
                handleException(e, "Could not upload files to Vault.")
            } finally {
                _state.update { it.copy(uploadProgress = UploadProgressState()) }
            }
        }
    }

    fun sendLibraryItemsToVault(
        mediaKeys: List<String>,
        mode: String,
        notes: String = "",
        tags: String = "",
        albumId: String = "",
        onDone: (() -> Unit)? = null
    ) {
        if (mediaKeys.isEmpty()) return
        viewModelScope.launch {
            var okCount = 0
            var lastNotice: String? = null
            val movedKeys = mutableSetOf<String>()
            for (key in mediaKeys) {
                try {
                    val resp = app.apiClient.vaultFromLibrary(
                        mediaKey = key,
                        mode = mode,
                        notes = notes,
                        tags = tags,
                        albumId = albumId
                    )
                    if (resp.ok) {
                        okCount++
                        lastNotice = resp.notice
                        if (mode == "move") movedKeys += resp.removedKeys.orEmpty() + key
                    } else {
                        toast(resp.error ?: "Vault transfer failed.")
                    }
                } catch (e: Throwable) {
                    handleException(e, "Could not transfer item to Vault.")
                    break
                }
            }
            if (okCount > 0) {
                if (okCount == 1 && !lastNotice.isNullOrBlank()) {
                    toast(lastNotice)
                } else {
                    toast("${if (mode == "move") "Moved" else "Copied"} $okCount items to Vault.")
                }
                if (mode == "move") {
                    app.mediaLoaders.clearLibraryCaches()
                    refreshPhotos(reset = true)
                    descriptionSearch.forget(movedKeys)
                    layers.forget(movedKeys)
                    people.libraryChanged()
                    _state.value.activeAlbum?.let { loadAlbumItems(it.id, reset = true) }
                }
                if (_state.value.vaultStatus?.unlocked == true) {
                    refreshVaultItems()
                } else {
                    refreshVaultStatus()
                }
                onDone?.invoke()
            }
        }
    }

    fun patchVaultItem(
        itemId: String,
        notes: String?,
        tags: List<String>?,
        albumIds: List<String>?,
        onUpdated: ((ApiVaultItem) -> Unit)? = null
    ) {
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchVaultItem(itemId, notes, tags, albumIds)
                _state.update { s ->
                    s.copy(vaultItems = s.vaultItems.map { if (it.id == itemId) updated else it })
                }
                toast("Saved vault item details.")
                refreshVaultItems()
                onUpdated?.invoke(updated)
            } catch (e: Throwable) {
                handleException(e, "Could not update vault item.")
            }
        }
    }

    fun deleteVaultItems(itemIds: List<String>, unexclude: Boolean, onDone: (() -> Unit)? = null) {
        if (itemIds.isEmpty()) return
        viewModelScope.launch {
            var deleted = 0
            for (id in itemIds) {
                try {
                    app.apiClient.deleteVaultItem(id, unexclude = unexclude)
                    deleted++
                } catch (e: Throwable) {
                    handleException(e, "Could not delete vault item.")
                    break
                }
            }
            if (deleted > 0) {
                toast("Deleted $deleted item${if (deleted == 1) "" else "s"} from Vault.")
                refreshVaultItems()
                onDone?.invoke()
            }
        }
    }

    fun createVaultAlbum(name: String) {
        val trimmed = name.trim()
        if (trimmed.isEmpty()) {
            toast("Enter a vault album name.")
            return
        }
        viewModelScope.launch {
            try {
                val created = app.apiClient.createVaultAlbum(trimmed)
                toast("Created vault album \"${created.name}\".")
                refreshVaultItems()
            } catch (e: Throwable) {
                handleException(e, "Could not create vault album.")
            }
        }
    }

    fun renameVaultAlbum(albumId: String, name: String) {
        viewModelScope.launch {
            try {
                val updated = app.apiClient.patchVaultAlbum(albumId, name.trim())
                toast("Renamed vault album to \"${updated.name}\".")
                refreshVaultItems()
            } catch (e: Throwable) {
                handleException(e, "Could not rename vault album.")
            }
        }
    }

    fun deleteVaultAlbum(albumId: String) {
        viewModelScope.launch {
            try {
                app.apiClient.deleteVaultAlbum(albumId)
                if (_state.value.vaultSelectedAlbumId == albumId) {
                    vaultSearchJob?.cancel()
                    vaultItemsJob?.cancel()
                    _state.update {
                        it.copy(
                            vaultSelectedAlbumId = null,
                            vaultFavouritesOnly = false,
                            vaultItems = emptyList(),
                            vaultLoading = true,
                            vaultQuery = "",
                            vaultKindFilter = "all"
                        )
                    }
                }
                toast("Vault album deleted. Encrypted items remain in the vault.")
                refreshVaultItems()
            } catch (e: Throwable) {
                handleException(e, "Could not delete vault album.")
            }
        }
    }

    fun addItemsToVaultAlbum(albumId: String, itemIds: List<String>) {
        if (itemIds.isEmpty()) return
        viewModelScope.launch {
            try {
                app.apiClient.addItemsToVaultAlbum(albumId, itemIds)
                toast("Added ${itemIds.size} item${if (itemIds.size == 1) "" else "s"} to vault album.")
                refreshVaultItems()
            } catch (e: Throwable) {
                handleException(e, "Could not add items to vault album.")
            }
        }
    }

    fun removeItemFromVaultAlbum(albumId: String, itemId: String) {
        viewModelScope.launch {
            try {
                app.apiClient.removeItemFromVaultAlbum(albumId, itemId)
                toast("Removed item from vault album.")
                refreshVaultItems()
            } catch (e: Throwable) {
                handleException(e, "Could not remove item from vault album.")
            }
        }
    }

    // --- Settings ---

    fun setLockVaultOnBackground(enabled: Boolean) {
        app.secureStore.lockVaultOnBackground = enabled
        _state.update { it.copy(lockVaultOnBackground = enabled) }
    }

    fun setFlagSecureEnabled(enabled: Boolean) {
        app.secureStore.flagSecureEnabled = enabled
        _state.update { it.copy(flagSecureEnabled = enabled) }
    }

    fun clearLibraryCache() {
        viewModelScope.launch {
            app.mediaLoaders.clearLibraryCaches()
            toast("Cleared library thumbnail cache.")
        }
    }

    class Factory(private val app: GpbApp) : ViewModelProvider.Factory {
        @Suppress("UNCHECKED_CAST")
        override fun <T : ViewModel> create(modelClass: Class<T>): T {
            return AppViewModel(app) as T
        }
    }
}
