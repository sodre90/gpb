package dev.gpb.app.ui.screens

import android.net.Uri
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.AddPhotoAlternate
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.FolderZip
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.RemoveCircleOutline
import androidx.compose.material.icons.rounded.Star
import androidx.compose.material.icons.rounded.StarBorder
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.request.ImageRequest
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiItem
import dev.gpb.app.ui.components.ConfirmDialog
import dev.gpb.app.ui.components.LoadMoreNearTheEnd
import dev.gpb.app.ui.components.TextPromptDialog

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AlbumDetailScreen(
    album: ApiAlbum,
    items: List<ApiItem>,
    total: Int,
    hasMore: Boolean,
    loading: Boolean,
    loadingMore: Boolean,
    gridState: LazyGridState,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onBack: () -> Unit,
    onLoadMore: () -> Unit,
    onOpenItem: (index: Int) -> Unit,
    onUploadUris: (List<Uri>) -> Unit,
    onDownloadAll: () -> Unit,
    onDownloadZip: () -> Unit,
    onRename: (String) -> Unit,
    onDelete: () -> Unit,
    onRemoveItem: (mediaKey: String) -> Unit,
    onToggleFavourite: () -> Unit,
    favouritesOnly: Boolean,
    onToggleFavouritesOnly: (Boolean) -> Unit,
    onToggleItemFavourite: (ApiItem) -> Unit,
    onSetSyncMode: (String) -> Unit
) {
    BackHandler(onBack = onBack)
    val context = LocalContext.current
    var showMenu by remember { mutableStateOf(false) }
    var showRenameDialog by remember { mutableStateOf(false) }
    var showDeleteConfirm by remember { mutableStateOf(false) }
    var selectedKeyForRemove by remember { mutableStateOf<String?>(null) }

    val mediaPicker = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.PickMultipleVisualMedia(maxItems = 50)
    ) { uris ->
        if (uris.isNotEmpty()) onUploadUris(uris)
    }

    LoadMoreNearTheEnd(
        gridState,
        loadedCount = items.size,
        hasMore = hasMore,
        firstPageLoading = loading,
        onLoadMore = onLoadMore
    )

    Scaffold(
        topBar = {
            TopAppBar(
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                    }
                },
                title = {
                    Text(
                        text = album.title,
                        fontWeight = FontWeight.SemiBold,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis
                    )
                },
                actions = {
                    if (!album.isLocal) {
                        IconButton(onClick = onToggleFavourite) {
                            Icon(
                                imageVector = if (album.favourite) Icons.Rounded.Star else Icons.Rounded.StarBorder,
                                contentDescription = "Toggle favourite",
                                tint = if (album.favourite) Color(0xFFF59E0B) else MaterialTheme.colorScheme.onSurface
                            )
                        }
                    } else {
                        Box {
                            IconButton(onClick = { showMenu = true }) {
                                Icon(Icons.Rounded.MoreVert, contentDescription = "Album actions")
                            }
                            DropdownMenu(expanded = showMenu, onDismissRequest = { showMenu = false }) {
                                DropdownMenuItem(
                                    text = { Text("Rename album") },
                                    leadingIcon = { Icon(Icons.Rounded.Edit, contentDescription = null) },
                                    onClick = {
                                        showMenu = false
                                        showRenameDialog = true
                                    }
                                )
                                DropdownMenuItem(
                                    text = { Text("Delete album", color = MaterialTheme.colorScheme.error) },
                                    leadingIcon = {
                                        Icon(
                                            Icons.Rounded.Delete,
                                            contentDescription = null,
                                            tint = MaterialTheme.colorScheme.error
                                        )
                                    },
                                    onClick = {
                                        showMenu = false
                                        showDeleteConfirm = true
                                    }
                                )
                            }
                        }
                    }
                }
            )
        },
        floatingActionButton = {
            if (album.isLocal) {
                ExtendedFloatingActionButton(
                    onClick = {
                        mediaPicker.launch(
                            PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageAndVideo)
                        )
                    },
                    icon = { Icon(Icons.Rounded.AddPhotoAlternate, contentDescription = "Upload") },
                    text = { Text("Upload") }
                )
            }
        }
    ) { padding ->
        LazyVerticalGrid(
            columns = GridCells.Fixed(3),
            state = gridState,
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
            horizontalArrangement = Arrangement.spacedBy(2.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
            contentPadding = PaddingValues(bottom = 92.dp)
        ) {
            item(span = { GridItemSpan(maxLineSpan) }) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 16.dp, vertical = 12.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    if (album.hasCover && !album.coverUrl.isNullOrBlank()) {
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(160.dp)
                                .background(MaterialTheme.colorScheme.surfaceVariant, RoundedCornerShape(18.dp))
                        ) {
                            AsyncImage(
                                model = ImageRequest.Builder(context)
                                    .data(resolveUrl(album.coverUrl))
                                    .crossfade(true)
                                    .build(),
                                imageLoader = imageLoader,
                                contentDescription = album.title,
                                contentScale = ContentScale.Crop,
                                modifier = Modifier
                                    .fillMaxSize()
                                    .background(MaterialTheme.colorScheme.surfaceVariant, RoundedCornerShape(18.dp))
                            )
                            Surface(
                                color = Color.Black.copy(alpha = 0.55f),
                                shape = RoundedCornerShape(10.dp),
                                modifier = Modifier
                                    .align(Alignment.BottomStart)
                                    .padding(10.dp)
                            ) {
                                Text(
                                    text = "${if (album.isLocal) "Local album" else "Google album"} · $total item${if (total == 1) "" else "s"}",
                                    style = MaterialTheme.typography.labelMedium,
                                    color = Color.White,
                                    modifier = Modifier.padding(horizontal = 10.dp, vertical = 4.dp)
                                )
                            }
                        }
                    } else {
                        Text(
                            text = "${if (album.isLocal) "Local album" else "Google album"} · $total item${if (total == 1) "" else "s"}",
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }

                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                        Button(
                            onClick = onDownloadAll,
                            enabled = items.any { !it.imageUrl.isNullOrBlank() },
                            shape = RoundedCornerShape(12.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Icon(Icons.Rounded.Download, contentDescription = null, modifier = Modifier.size(18.dp))
                            Spacer(Modifier.width(6.dp))
                            Text("Save to phone")
                        }
                        OutlinedButton(
                            onClick = onDownloadZip,
                            enabled = album.doneCount > 0 || items.any { !it.imageUrl.isNullOrBlank() },
                            shape = RoundedCornerShape(12.dp)
                        ) {
                            Icon(Icons.Rounded.FolderZip, contentDescription = null, modifier = Modifier.size(18.dp))
                            Spacer(Modifier.width(4.dp))
                            Text(".zip")
                        }
                    }

                    FilterChip(
                        selected = favouritesOnly,
                        onClick = { onToggleFavouritesOnly(!favouritesOnly) },
                        label = { Text("★ Favourites") }
                    )

                    if (!album.isLocal) {
                        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                            Text(
                                text = "Backup mode",
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant
                            )
                            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                listOf(
                                    "none" to "No",
                                    "all" to "Everything",
                                    "picked" to "Picked items"
                                ).forEach { (mode, label) ->
                                    FilterChip(
                                        selected = album.syncMode == mode,
                                        onClick = { onSetSyncMode(mode) },
                                        label = { Text(label) }
                                    )
                                }
                            }
                        }
                    }
                }
            }

            if (loading && items.isEmpty()) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(32.dp),
                        contentAlignment = Alignment.Center
                    ) {
                        CircularProgressIndicator()
                    }
                }
            } else if (items.isEmpty()) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(32.dp),
                        contentAlignment = Alignment.Center
                    ) {
                        Text(
                            text = when {
                                favouritesOnly -> "No favourites in this album yet."
                                album.isLocal -> "No items yet. Tap Upload to add photos or videos."
                                else -> "No items listed in this album yet."
                            },
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                }
            } else {
                itemsIndexed(items, key = { _, item -> item.mediaKey }) { index, item ->
                    Box {
                        PhotoGridCell(
                            item = item,
                            imageUrl = resolveUrl(item.thumbUrl),
                            imageLoader = imageLoader,
                            selected = false,
                            selectionMode = false,
                            onClick = { onOpenItem(index) },
                            onLongClick = {
                                if (album.isLocal) {
                                    selectedKeyForRemove = item.mediaKey
                                }
                            },
                            favourite = item.favourite,
                            onToggleFavourite = { onToggleItemFavourite(item) }
                        )
                        if (album.isLocal) {
                            IconButton(
                                onClick = { selectedKeyForRemove = item.mediaKey },
                                modifier = Modifier
                                    .align(Alignment.TopStart)
                                    .size(28.dp)
                            ) {
                                Icon(
                                    Icons.Rounded.RemoveCircleOutline,
                                    contentDescription = "Remove from album",
                                    tint = Color.White,
                                    modifier = Modifier
                                        .size(18.dp)
                                        .background(Color.Black.copy(alpha = 0.5f), RoundedCornerShape(9.dp))
                                )
                            }
                        }
                    }
                }
            }

            if (loadingMore) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(16.dp),
                        contentAlignment = Alignment.Center
                    ) {
                        CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
                    }
                }
            }
        }
    }

    if (showRenameDialog) {
        TextPromptDialog(
            title = "Rename local album",
            label = "Album name",
            initialValue = album.title,
            confirmText = "Rename",
            onConfirm = { name ->
                onRename(name)
                showRenameDialog = false
            },
            onDismiss = { showRenameDialog = false }
        )
    }

    if (showDeleteConfirm) {
        ConfirmDialog(
            title = "Delete local album?",
            message = "\"${album.title}\" will be removed from gpb. Your Google Photos library and any Google photos are never deleted.",
            confirmText = "Delete",
            destructive = true,
            onConfirm = {
                showDeleteConfirm = false
                onDelete()
            },
            onDismiss = { showDeleteConfirm = false }
        )
    }

    selectedKeyForRemove?.let { key ->
        ConfirmDialog(
            title = "Remove item from album?",
            message = "This removes the item from \"${album.title}\". Google Photos originals are never touched.",
            confirmText = "Remove",
            onConfirm = {
                onRemoveItem(key)
                selectedKeyForRemove = null
            },
            onDismiss = { selectedKeyForRemove = null }
        )
    }
}
