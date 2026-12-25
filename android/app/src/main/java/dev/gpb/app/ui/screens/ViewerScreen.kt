package dev.gpb.app.ui.screens

import androidx.activity.compose.BackHandler
import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.FolderCopy
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import coil.ImageLoader
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.state.PhotoInfoLookup
import dev.gpb.app.state.PhotoInfoState
import dev.gpb.app.ui.components.AuthenticatedVideoPlayer
import dev.gpb.app.ui.components.ZoomableImage
import dev.gpb.app.ui.components.formatBytes
import dev.gpb.app.ui.components.formatTimestamp
import okhttp3.OkHttpClient

private val PERSON_WIDTH = 124.dp

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ViewerScreen(
    items: List<ApiItem>,
    initialIndex: Int,
    infoOpen: Boolean,
    photoInfo: PhotoInfoLookup,
    localAlbums: List<ApiAlbum>,
    vaultAlbums: List<ApiVaultAlbum>,
    vaultUnlocked: Boolean,
    imageLoader: ImageLoader,
    okHttpClient: OkHttpClient,
    resolveUrl: (String) -> String,
    onClose: () -> Unit,
    onPageShown: (index: Int) -> Unit,
    onInfoOpenChange: (open: Boolean) -> Unit,
    onOpenPerson: (ApiPerson) -> Unit,
    onDownload: (ApiItem) -> Unit,
    onAddToLocalAlbum: (albumId: String, mediaKey: String) -> Unit,
    onCreateLocalAlbumAndAdd: (title: String, mediaKey: String) -> Unit,
    onSendToVault: (mediaKey: String, mode: String, notes: String, tags: String, albumId: String) -> Unit
) {
    BackHandler(onBack = onClose)
    if (items.isEmpty()) {
        LaunchedEffect(Unit) { onClose() }
        return
    }
    val safeIndex = initialIndex.coerceIn(0, items.lastIndex)
    val pagerState = rememberPagerState(initialPage = safeIndex, pageCount = { items.size })
    val current = items[pagerState.currentPage]
    LaunchedEffect(pagerState.currentPage) { onPageShown(pagerState.currentPage) }
    var chromeVisible by remember { mutableStateOf(true) }
    var showAlbumDialog by remember { mutableStateOf(false) }
    var showVaultDialog by remember { mutableStateOf(false) }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black)
    ) {
        HorizontalPager(
            state = pagerState,
            modifier = Modifier.fillMaxSize()
        ) { page ->
            val item = items[page]
            val mediaPath = item.imageUrl ?: item.thumbUrl
            val fullUrl = resolveUrl(mediaPath)
            if (item.isVideo && !item.imageUrl.isNullOrBlank()) {
                AuthenticatedVideoPlayer(
                    videoUrl = fullUrl,
                    okHttpClient = okHttpClient,
                    isActive = page == pagerState.currentPage
                )
            } else {
                ZoomableImage(
                    imageUrl = fullUrl,
                    contentDescription = item.filename,
                    imageLoader = imageLoader,
                    onSingleTap = { chromeVisible = !chromeVisible }
                )
            }
        }

        if (chromeVisible) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(
                        Brush.verticalGradient(
                            colors = listOf(Color.Black.copy(alpha = 0.7f), Color.Transparent)
                        )
                    )
                    .statusBarsPadding()
                    .padding(horizontal = 8.dp, vertical = 6.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                IconButton(onClick = onClose) {
                    Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back", tint = Color.White)
                }
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = current.filename.ifBlank { current.mediaKey },
                        style = MaterialTheme.typography.titleMedium,
                        color = Color.White,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis
                    )
                    if (!current.capturedAt.isNullOrBlank()) {
                        Text(
                            text = formatTimestamp(current.capturedAt),
                            style = MaterialTheme.typography.labelSmall,
                            color = Color.White.copy(alpha = 0.8f)
                        )
                    }
                }
                Text(
                    text = "${pagerState.currentPage + 1}/${items.size}",
                    style = MaterialTheme.typography.labelMedium,
                    color = Color.White.copy(alpha = 0.85f),
                    modifier = Modifier.padding(end = 8.dp)
                )
            }

            Row(
                modifier = Modifier
                    .align(Alignment.BottomCenter)
                    .fillMaxWidth()
                    .background(
                        Brush.verticalGradient(
                            colors = listOf(Color.Transparent, Color.Black.copy(alpha = 0.8f))
                        )
                    )
                    .navigationBarsPadding()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.SpaceEvenly,
                verticalAlignment = Alignment.CenterVertically
            ) {
                ViewerAction("Download", Icons.Rounded.Download, enabled = !current.imageUrl.isNullOrBlank()) {
                    onDownload(current)
                }
                ViewerAction("Album", Icons.Rounded.FolderCopy) {
                    showAlbumDialog = true
                }
                ViewerAction("Vault", Icons.Rounded.Lock) {
                    showVaultDialog = true
                }
                ViewerAction("Info", Icons.Rounded.Info) {
                    onInfoOpenChange(true)
                }
            }
        }
    }

    if (infoOpen) {
        PhotoInfoSheet(
            item = current,
            photoInfo = photoInfo,
            imageLoader = imageLoader,
            resolveUrl = resolveUrl,
            onOpenPerson = onOpenPerson,
            onDismiss = { onInfoOpenChange(false) }
        )
    }

    if (showAlbumDialog) {
        PickLocalAlbumDialog(
            localAlbums = localAlbums,
            onPickAlbum = { albumId ->
                onAddToLocalAlbum(albumId, current.mediaKey)
                showAlbumDialog = false
            },
            onCreateAndAdd = { title ->
                onCreateLocalAlbumAndAdd(title, current.mediaKey)
                showAlbumDialog = false
            },
            onDismiss = { showAlbumDialog = false }
        )
    }

    if (showVaultDialog) {
        SendToVaultDialog(
            itemCount = 1,
            vaultAlbums = vaultAlbums,
            vaultUnlocked = vaultUnlocked,
            onConfirm = { mode, notes, tags, albumId ->
                onSendToVault(current.mediaKey, mode, notes, tags, albumId)
                showVaultDialog = false
            },
            onDismiss = { showVaultDialog = false }
        )
    }
}

@Composable
private fun ViewerAction(
    label: String,
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    enabled: Boolean = true,
    onClick: () -> Unit
) {
    Column(horizontalAlignment = Alignment.CenterHorizontally) {
        IconButton(onClick = onClick, enabled = enabled) {
            Icon(
                imageVector = icon,
                contentDescription = label,
                tint = if (enabled) Color.White else Color.White.copy(alpha = 0.35f)
            )
        }
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = if (enabled) Color.White else Color.White.copy(alpha = 0.35f)
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun PhotoInfoSheet(
    item: ApiItem,
    photoInfo: PhotoInfoLookup,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onOpenPerson: (ApiPerson) -> Unit,
    onDismiss: () -> Unit
) {
    val state by photoInfo.state.collectAsStateWithLifecycle()
    DisposableEffect(item.mediaKey) {
        photoInfo.ask(item.mediaKey)
        onDispose { photoInfo.forget() }
    }
    // Opened in full, the sheet grows upwards when the answer arrives and the lines below stay put.
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 24.dp, vertical = 12.dp)
                .navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            Text("Details", style = MaterialTheme.typography.titleLarge)
            Spacer(Modifier.height(4.dp))
            WhatIsInThePhoto(state.about(item.mediaKey), imageLoader, resolveUrl, onOpenPerson)
            InfoLine("Filename", item.filename.ifBlank { "—" })
            InfoLine("Captured", formatTimestamp(item.capturedAt))
            InfoLine("Size", formatBytes(item.sizeBytes))
            InfoLine("Type", if (item.isVideo) "Video" else "Photo")
            InfoLine("Origin", if (item.isLocal) "Local album upload" else "Google Photos")
            InfoLine("State", item.state)
            InfoLine("Media key", item.mediaKey)
            Spacer(Modifier.height(8.dp))
        }
    }
}

@Composable
private fun WhatIsInThePhoto(
    state: PhotoInfoState,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onOpenPerson: (ApiPerson) -> Unit
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .animateContentSize(),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        val info = state.info
        when {
            state.loading -> StillAsking()
            state.failed -> QuietLine("Could not ask the server what is in this photo.")
            info != null -> {
                info.descriptionFound?.let { Text(it, style = MaterialTheme.typography.bodyLarge) }
                if (info.descriptionAwaited) QuietLine("gpb has not described this photo yet.")
                if (info.peopleFound.isNotEmpty()) {
                    PeopleInPhoto(info.peopleFound, imageLoader, resolveUrl, onOpenPerson)
                }
                if (info.peopleAwaited) QuietLine("gpb has not looked for people in this photo yet.")
            }
        }
    }
}

@Composable
private fun StillAsking() {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(48.dp),
        contentAlignment = Alignment.Center
    ) {
        CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
    }
}

@Composable
private fun QuietLine(text: String) {
    Text(text, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
private fun PeopleInPhoto(
    people: List<ApiPerson>,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onOpenPerson: (ApiPerson) -> Unit
) {
    Text("People", style = MaterialTheme.typography.titleSmall)
    LazyRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        items(people, key = { it.id }) { person ->
            PersonCell(
                person,
                imageLoader,
                resolveUrl,
                onClick = { onOpenPerson(person) },
                modifier = Modifier.width(PERSON_WIDTH),
                showPhotoCount = false
            )
        }
    }
}

@Composable
private fun InfoLine(label: String, value: String) {
    Column {
        Text(label, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(value, style = MaterialTheme.typography.bodyLarge)
    }
}
