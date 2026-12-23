package dev.gpb.app.ui.screens

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.horizontalScroll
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
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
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
import coil.ImageLoader
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.data.ApiVaultItem
import dev.gpb.app.ui.components.AuthenticatedVideoPlayer
import dev.gpb.app.ui.components.ConfirmDialog
import dev.gpb.app.ui.components.ZoomableImage
import dev.gpb.app.ui.components.formatBytes
import dev.gpb.app.ui.components.formatTimestamp
import okhttp3.OkHttpClient

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun VaultViewerScreen(
    items: List<ApiVaultItem>,
    initialIndex: Int,
    albums: List<ApiVaultAlbum>,
    vaultImageLoader: ImageLoader,
    okHttpClient: OkHttpClient,
    resolveUrl: (String) -> String,
    onClose: () -> Unit,
    onSaveMeta: (itemId: String, notes: String, tags: List<String>, albumIds: List<String>) -> Unit,
    onDownload: (ApiVaultItem) -> Unit,
    onDelete: (itemId: String, unexclude: Boolean) -> Unit
) {
    BackHandler(onBack = onClose)
    if (items.isEmpty()) {
        LaunchedEffect(Unit) { onClose() }
        return
    }
    val pagerState = rememberPagerState(
        initialPage = initialIndex.coerceIn(0, items.lastIndex),
        pageCount = { items.size }
    )
    val current = items[pagerState.currentPage]
    var chromeVisible by remember { mutableStateOf(true) }
    var showMetaSheet by remember { mutableStateOf(false) }
    var showDownloadWarning by remember { mutableStateOf(false) }
    var showDeleteConfirm by remember { mutableStateOf(false) }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black)
    ) {
        HorizontalPager(state = pagerState, modifier = Modifier.fillMaxSize()) { page ->
            val item = items[page]
            val fullUrl = resolveUrl(item.fileUrl)
            when (item.kind) {
                "video" -> AuthenticatedVideoPlayer(
                    videoUrl = fullUrl,
                    okHttpClient = okHttpClient,
                    isActive = page == pagerState.currentPage
                )
                "photo" -> ZoomableImage(
                    imageUrl = fullUrl,
                    contentDescription = item.filename,
                    imageLoader = vaultImageLoader,
                    onSingleTap = { chromeVisible = !chromeVisible }
                )
                else -> Box(
                    modifier = Modifier.fillMaxSize(),
                    contentAlignment = Alignment.Center
                ) {
                    Column(horizontalAlignment = Alignment.CenterHorizontally) {
                        Icon(
                            Icons.Rounded.Description,
                            contentDescription = null,
                            tint = Color.White.copy(alpha = 0.8f),
                            modifier = Modifier.size(72.dp)
                        )
                        Spacer(Modifier.height(12.dp))
                        Text(item.filename, color = Color.White, style = MaterialTheme.typography.titleMedium)
                        Text(
                            "${item.mime} · ${formatBytes(item.size)}",
                            color = Color.White.copy(alpha = 0.7f),
                            style = MaterialTheme.typography.bodyMedium
                        )
                    }
                }
            }
        }

        if (chromeVisible) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(
                        Brush.verticalGradient(listOf(Color.Black.copy(alpha = 0.75f), Color.Transparent))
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
                        text = current.filename,
                        style = MaterialTheme.typography.titleMedium,
                        color = Color.White,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis
                    )
                    Text(
                        text = "${formatBytes(current.size)} · ${formatTimestamp(current.capturedAt ?: current.addedAt)}",
                        style = MaterialTheme.typography.labelSmall,
                        color = Color.White.copy(alpha = 0.8f)
                    )
                }
            }

            Row(
                modifier = Modifier
                    .align(Alignment.BottomCenter)
                    .fillMaxWidth()
                    .background(
                        Brush.verticalGradient(listOf(Color.Transparent, Color.Black.copy(alpha = 0.8f)))
                    )
                    .navigationBarsPadding()
                    .padding(horizontal = 16.dp, vertical = 12.dp),
                horizontalArrangement = Arrangement.SpaceEvenly
            ) {
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    IconButton(onClick = { showMetaSheet = true }) {
                        Icon(Icons.Rounded.Edit, contentDescription = "Edit details", tint = Color.White)
                    }
                    Text("Details", style = MaterialTheme.typography.labelSmall, color = Color.White)
                }
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    IconButton(onClick = { showDownloadWarning = true }) {
                        Icon(Icons.Rounded.Download, contentDescription = "Download", tint = Color.White)
                    }
                    Text("Download", style = MaterialTheme.typography.labelSmall, color = Color.White)
                }
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    IconButton(onClick = { showDeleteConfirm = true }) {
                        Icon(Icons.Rounded.Delete, contentDescription = "Delete", tint = Color(0xFFF87171))
                    }
                    Text("Delete", style = MaterialTheme.typography.labelSmall, color = Color(0xFFF87171))
                }
            }
        }
    }

    if (showMetaSheet) {
        var notes by remember(current.id) { mutableStateOf(current.notes.orEmpty()) }
        var tagsRaw by remember(current.id) { mutableStateOf(current.tags.orEmpty().joinToString(", ")) }
        var selectedAlbums by remember(current.id) { mutableStateOf(current.albumIds.orEmpty().toSet()) }

        ModalBottomSheet(onDismissRequest = { showMetaSheet = false }) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 24.dp, vertical = 12.dp)
                    .navigationBarsPadding(),
                verticalArrangement = Arrangement.spacedBy(12.dp)
            ) {
                Text("Vault item details", style = MaterialTheme.typography.titleLarge)
                OutlinedTextField(
                    value = notes,
                    onValueChange = { notes = it },
                    label = { Text("Notes") },
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = tagsRaw,
                    onValueChange = { tagsRaw = it },
                    label = { Text("Tags (comma-separated)") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                if (albums.isNotEmpty()) {
                    Text("Vault albums", style = MaterialTheme.typography.labelMedium)
                    Row(
                        modifier = Modifier.horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        albums.forEach { va ->
                            val included = va.id in selectedAlbums
                            FilterChip(
                                selected = included,
                                onClick = {
                                    selectedAlbums = if (included) selectedAlbums - va.id else selectedAlbums + va.id
                                },
                                label = { Text(va.name) }
                            )
                        }
                    }
                }
                Button(
                    onClick = {
                        val tags = tagsRaw.split(',').map { it.trim() }.filter { it.isNotEmpty() }
                        onSaveMeta(current.id, notes.trim(), tags, selectedAlbums.toList())
                        showMetaSheet = false
                    },
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Text("Save changes")
                }
            }
        }
    }

    if (showDownloadWarning) {
        ConfirmDialog(
            title = "Download plaintext copy?",
            message = "A decrypted copy of \"${current.filename}\" will be saved unencrypted to gpb-vault on your phone.",
            confirmText = "Download",
            onConfirm = {
                showDownloadWarning = false
                onDownload(current)
            },
            onDismiss = { showDownloadWarning = false }
        )
    }

    if (showDeleteConfirm) {
        var unexclude by remember { mutableStateOf(false) }
        AlertDialog(
            onDismissRequest = { showDeleteConfirm = false },
            title = { Text("Delete from Vault?") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    Text("Permanently erases \"${current.filename}\" from the encrypted vault.")
                    if (!current.sourceMediaKey.isNullOrBlank()) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween
                        ) {
                            Text("Allow Google Photos re-sync", modifier = Modifier.weight(1f))
                            Switch(checked = unexclude, onCheckedChange = { unexclude = it })
                        }
                    }
                }
            },
            confirmButton = {
                Button(
                    colors = ButtonDefaults.buttonColors(containerColor = MaterialTheme.colorScheme.error),
                    onClick = {
                        showDeleteConfirm = false
                        onDelete(current.id, unexclude)
                        onClose()
                    }
                ) { Text("Delete") }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteConfirm = false }) { Text("Cancel") }
            }
        )
    }
}
