package dev.gpb.app.ui.screens

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.grid.rememberLazyGridState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Collections
import androidx.compose.material.icons.rounded.Home
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.PhotoLibrary
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.gpb.app.GpbApp
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.RecognitionStatus
import dev.gpb.app.state.AppViewModel
import dev.gpb.app.state.MainTab
import dev.gpb.app.state.UiState

@Composable
fun MainScaffold(
    app: GpbApp,
    state: UiState,
    viewModel: AppViewModel
) {
    val context = LocalContext.current
    var viewerItems by remember { mutableStateOf<List<ApiItem>?>(null) }
    var viewerIndex by remember { mutableStateOf(0) }
    var vaultViewerIndex by remember { mutableStateOf<Int?>(null) }
    var showReview by remember { mutableStateOf(false) }

    val localAlbums = state.localAlbums
    val vaultUnlocked = state.vaultStatus?.unlocked == true
    val recognition = state.status?.recognition ?: RecognitionStatus()
    val description by viewModel.descriptionSearch.state.collectAsStateWithLifecycle()
    val people by viewModel.people.state.collectAsStateWithLifecycle()

    // Kept here so that coming back from a person or a photo finds the grid where it was left.
    val photosGridState = key(state.photosKind, state.photosShown) { rememberLazyGridState() }
    val matchesGridState = key(description.phrase, description.kind) { rememberLazyGridState() }
    val albumGridState = key(state.activeAlbum?.id) { rememberLazyGridState() }
    val peopleGridState = key(people.showHidden) { rememberLazyGridState() }
    val personGridState = key(people.page?.person?.id, people.page?.kind) { rememberLazyGridState() }

    LaunchedEffect(vaultUnlocked) {
        if (!vaultUnlocked) {
            vaultViewerIndex = null
        }
    }

    var pendingDownloadAction by remember { mutableStateOf<(() -> Unit)?>(null) }
    val writeStoragePermissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        val action = pendingDownloadAction
        pendingDownloadAction = null
        if (granted) {
            action?.invoke()
        } else {
            Toast.makeText(
                context,
                "Storage permission is required to save downloads on Android 8–9.",
                Toast.LENGTH_LONG
            ).show()
        }
    }

    fun runWithStoragePermission(action: () -> Unit) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            action()
            return
        }
        val granted = ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.WRITE_EXTERNAL_STORAGE
        ) == PackageManager.PERMISSION_GRANTED
        if (granted) {
            action()
        } else {
            pendingDownloadAction = action
            writeStoragePermissionLauncher.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        }
    }

    // Full-screen viewers overlay the navigation bar cleanly.
    if (viewerItems != null) {
        ViewerScreen(
            items = viewerItems!!,
            initialIndex = viewerIndex,
            localAlbums = localAlbums,
            vaultAlbums = state.vaultAlbums,
            vaultUnlocked = vaultUnlocked,
            imageLoader = app.mediaLoaders.libraryLoader,
            okHttpClient = app.apiClient.okHttpClient,
            resolveUrl = { app.apiClient.resolveUrl(it) },
            onClose = { viewerItems = null },
            onDownload = { item -> runWithStoragePermission { viewModel.downloadLibraryItem(item) } },
            onAddToLocalAlbum = { albumId, key -> viewModel.addItemsToLocalAlbum(albumId, listOf(key)) },
            onCreateLocalAlbumAndAdd = { title, key ->
                viewModel.createLocalAlbum(title) { created ->
                    viewModel.addItemsToLocalAlbum(created.id, listOf(key))
                }
            },
            onSendToVault = { key, mode, notes, tags, albumId ->
                viewModel.sendLibraryItemsToVault(listOf(key), mode, notes, tags, albumId) {
                    if (mode == "move") viewerItems = null
                }
            }
        )
        return
    }

    if (vaultViewerIndex != null && state.vaultItems.isNotEmpty()) {
        VaultViewerScreen(
            items = state.vaultItems,
            initialIndex = vaultViewerIndex!!,
            albums = state.vaultAlbums,
            vaultImageLoader = app.mediaLoaders.vaultLoader,
            okHttpClient = app.apiClient.okHttpClient,
            resolveUrl = { app.apiClient.resolveUrl(it) },
            onClose = { vaultViewerIndex = null },
            onSaveMeta = { id, notes, tags, albumIds ->
                viewModel.patchVaultItem(id, notes, tags, albumIds)
            },
            onDownload = { item -> runWithStoragePermission { viewModel.downloadVaultItem(item) } },
            onDelete = { id, unexclude -> viewModel.deleteVaultItems(listOf(id), unexclude) }
        )
        return
    }

    if (showReview) {
        ReviewScreen(
            review = state.review,
            loading = state.reviewLoading,
            busy = state.reviewBusy,
            imageLoader = app.mediaLoaders.libraryLoader,
            resolveUrl = { app.apiClient.resolveUrl(it) },
            onBack = { showReview = false },
            onRefresh = { viewModel.refreshReview() },
            onResolve = { decision, keys -> viewModel.resolveReview(decision, keys) },
            onRemoveCopies = { viewModel.removeReviewCopies() },
            onLinkCopies = { viewModel.linkReviewCopies() },
            onOpenItems = { items, idx ->
                viewerItems = items
                viewerIndex = idx
            }
        )
        return
    }

    if (people.open && state.activeTab == MainTab.Photos) {
        val page = people.page
        if (page == null) {
            PeopleScreen(
                state = people,
                people = viewModel.people,
                gridState = peopleGridState,
                imageLoader = app.mediaLoaders.libraryLoader,
                resolveUrl = { app.apiClient.resolveUrl(it) }
            )
        } else {
            PersonScreen(
                state = people,
                page = page,
                people = viewModel.people,
                gridState = personGridState,
                imageLoader = app.mediaLoaders.libraryLoader,
                resolveUrl = { app.apiClient.resolveUrl(it) },
                onOpenItem = { idx ->
                    viewerItems = page.photos
                    viewerIndex = idx
                }
            )
        }
        return
    }

    if (state.activeAlbum != null && state.activeTab == MainTab.Albums) {
        AlbumDetailScreen(
            album = state.activeAlbum,
            items = state.albumItems,
            total = state.albumItemsTotal,
            hasMore = state.albumItemsHasMore,
            loading = state.albumItemsLoading,
            loadingMore = state.albumItemsLoadingMore,
            gridState = albumGridState,
            imageLoader = app.mediaLoaders.libraryLoader,
            resolveUrl = { app.apiClient.resolveUrl(it) },
            onBack = { viewModel.closeAlbum() },
            onLoadMore = { viewModel.loadAlbumItems(state.activeAlbum.id, reset = false) },
            onOpenItem = { idx ->
                viewerItems = state.albumItems
                viewerIndex = idx
            },
            onUploadUris = { uris -> viewModel.uploadToLocalAlbum(context, state.activeAlbum.id, uris) },
            onDownloadAll = { runWithStoragePermission { viewModel.downloadAlbumAll(state.activeAlbum) } },
            onDownloadZip = { runWithStoragePermission { viewModel.downloadAlbumZip(state.activeAlbum) } },
            onRename = { name -> viewModel.renameLocalAlbum(state.activeAlbum.id, name) },
            onDelete = { viewModel.deleteLocalAlbum(state.activeAlbum.id) {} },
            onRemoveItem = { key -> viewModel.removeItemFromLocalAlbum(state.activeAlbum.id, key) },
            onToggleFavourite = { viewModel.toggleAlbumFavourite(state.activeAlbum) },
            onSetSyncMode = { mode -> viewModel.setAlbumSyncMode(state.activeAlbum.id, mode) }
        )
        return
    }

    Scaffold(
        bottomBar = {
            NavigationBar {
                MainTab.entries.forEach { tab ->
                    val icon = when (tab) {
                        MainTab.Photos -> Icons.Rounded.PhotoLibrary
                        MainTab.Albums -> Icons.Rounded.Collections
                        MainTab.Vault -> Icons.Rounded.Lock
                        MainTab.Home -> Icons.Rounded.Home
                        MainTab.Settings -> Icons.Rounded.Settings
                    }
                    NavigationBarItem(
                        selected = state.activeTab == tab,
                        onClick = { viewModel.selectTab(tab) },
                        icon = { Icon(icon, contentDescription = tab.label) },
                        label = { Text(tab.label, maxLines = 1) }
                    )
                }
            }
        }
    ) { innerPadding ->
        val roomForTheTabs = PaddingValues(bottom = innerPadding.calculateBottomPadding())
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(roomForTheTabs)
                .consumeWindowInsets(roomForTheTabs)
        ) {
            when (state.activeTab) {
                MainTab.Photos -> PhotosScreen(
                    items = state.photos,
                    total = state.photosTotal,
                    query = state.photosQuery,
                    kind = state.photosKind,
                    gridState = photosGridState,
                    loading = state.photosLoading,
                    loadingMore = state.photosLoadingMore,
                    refreshing = state.photosRefreshing,
                    hasMore = state.photosHasMore,
                    localAlbums = localAlbums,
                    vaultAlbums = state.vaultAlbums,
                    vaultUnlocked = vaultUnlocked,
                    imageLoader = app.mediaLoaders.libraryLoader,
                    resolveUrl = { app.apiClient.resolveUrl(it) },
                    searchOffered = recognition.search,
                    description = description,
                    descriptionSearch = viewModel.descriptionSearch,
                    matchesGridState = matchesGridState,
                    peopleOffered = recognition.faces,
                    onOpenPeople = { viewModel.people.open() },
                    onQueryChange = { viewModel.setPhotosQuery(it) },
                    onKindChange = { viewModel.setPhotosKind(it) },
                    onRefresh = { viewModel.refreshPhotos(reset = true, pullToRefresh = true) },
                    onLoadMore = { viewModel.refreshPhotos(reset = false) },
                    onOpenItem = { shown, idx ->
                        viewerItems = shown
                        viewerIndex = idx
                    },
                    onDownloadSelection = { selected ->
                        runWithStoragePermission { viewModel.downloadLibraryBatch(selected) }
                    },
                    onAddSelectionToLocalAlbum = { albumId, keys ->
                        viewModel.addItemsToLocalAlbum(albumId, keys)
                    },
                    onCreateLocalAlbumAndAdd = { title, keys ->
                        viewModel.createLocalAlbum(title) { created ->
                            viewModel.addItemsToLocalAlbum(created.id, keys)
                        }
                    },
                    onSendSelectionToVault = { keys, mode, notes, tags, albumId ->
                        viewModel.sendLibraryItemsToVault(keys, mode, notes, tags, albumId)
                    }
                )

                MainTab.Albums -> AlbumsScreen(
                    albums = state.albums,
                    activeFilter = state.albumsFilter,
                    query = state.albumsQuery,
                    loading = state.albumsLoading,
                    imageLoader = app.mediaLoaders.libraryLoader,
                    resolveUrl = { app.apiClient.resolveUrl(it) },
                    onFilterChange = { viewModel.setAlbumsFilter(it) },
                    onQueryChange = { viewModel.setAlbumsQuery(it) },
                    onRefresh = { viewModel.refreshAlbums() },
                    onOpenAlbum = { viewModel.openAlbum(it) },
                    onCreateLocalAlbum = { viewModel.createLocalAlbum(it) }
                )

                MainTab.Vault -> VaultScreen(
                    status = state.vaultStatus,
                    loading = state.vaultLoading,
                    authLoading = state.vaultAuthLoading,
                    error = state.vaultError,
                    remainingSeconds = state.vaultRemainingSeconds,
                    items = state.vaultItems,
                    albums = state.vaultAlbums,
                    kindFilter = state.vaultKindFilter,
                    query = state.vaultQuery,
                    selectedAlbumId = state.vaultSelectedAlbumId,
                    warnings = state.vaultWarnings,
                    recoveryKeyToShow = state.recoveryKeyToShow,
                    vaultImageLoader = app.mediaLoaders.vaultLoader,
                    resolveUrl = { app.apiClient.resolveUrl(it) },
                    onRefresh = { viewModel.refreshVaultStatus() },
                    onInitVault = { p, c -> viewModel.initVault(p, c) },
                    onAcknowledgeRecoveryKey = { viewModel.acknowledgeRecoveryKey() },
                    onUnlockVault = { viewModel.unlockVault(it) },
                    onRecoverVault = { key, p, c, done -> viewModel.recoverVault(key, p, c, done) },
                    onLockVault = { viewModel.lockVault() },
                    onKindFilterChange = { viewModel.setVaultKindFilter(it) },
                    onQueryChange = { viewModel.setVaultQuery(it) },
                    onSelectAlbum = { viewModel.selectVaultAlbum(it) },
                    onCreateAlbum = { viewModel.createVaultAlbum(it) },
                    onRenameAlbum = { id, name -> viewModel.renameVaultAlbum(id, name) },
                    onDeleteAlbum = { viewModel.deleteVaultAlbum(it) },
                    onAddItemsToAlbum = { albumId, ids -> viewModel.addItemsToVaultAlbum(albumId, ids) },
                    onDownloadItems = { list, albumName ->
                        runWithStoragePermission { viewModel.downloadVaultBatch(list, albumName) }
                    },
                    onDownloadAlbumAll = { album ->
                        runWithStoragePermission { viewModel.downloadVaultAlbumAll(album) }
                    },
                    onDownloadAlbumZip = { album ->
                        runWithStoragePermission { viewModel.downloadVaultAlbumZip(album) }
                    },
                    onDeleteItems = { ids, unexclude -> viewModel.deleteVaultItems(ids, unexclude) },
                    onSealUris = { uris, albumId, notes, tags ->
                        viewModel.sealFilesToVault(context, uris, albumId, notes, tags)
                    },
                    onUploadUris = { uris, albumId, notes, tags ->
                        viewModel.uploadFilesToVault(context, uris, albumId, notes, tags)
                    },
                    onBeforeSystemPicker = { viewModel.suppressNextBackgroundAutoLock() },
                    onAfterSystemPicker = { viewModel.clearBackgroundAutoLockSuppression() },
                    onOpenItem = { idx -> vaultViewerIndex = idx }
                )

                MainTab.Home -> HomeScreen(
                    status = state.status,
                    loading = state.statusLoading,
                    syncStarting = state.syncStarting,
                    onRefresh = { viewModel.refreshStatus() },
                    onStartSync = { viewModel.triggerSync() },
                    onOpenReview = {
                        showReview = true
                        viewModel.refreshReview()
                    },
                    onOpenVault = { viewModel.selectTab(MainTab.Vault) }
                )

                MainTab.Settings -> SettingsScreen(
                    serverUrl = state.serverUrl,
                    serverVersion = state.status?.version,
                    pinnedCerts = state.pinnedCerts,
                    lockVaultOnBackground = state.lockVaultOnBackground,
                    flagSecureEnabled = state.flagSecureEnabled,
                    onToggleLockOnBackground = { viewModel.setLockVaultOnBackground(it) },
                    onToggleFlagSecure = { viewModel.setFlagSecureEnabled(it) },
                    onRemovePin = { viewModel.removePin(it) },
                    onClearLibraryCache = { viewModel.clearLibraryCache() },
                    onLogout = { viewModel.logout() }
                )
            }
        }
    }
}
