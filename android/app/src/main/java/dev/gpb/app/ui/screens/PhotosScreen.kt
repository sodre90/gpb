package dev.gpb.app.ui.screens

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.lazy.grid.rememberLazyGridState
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AddPhotoAlternate
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.CloudOff
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.FolderCopy
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.request.ImageRequest
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.state.PhotosListing
import dev.gpb.app.ui.components.LoadMoreNearTheEnd

private val photoKinds = listOf("all" to "All", "photo" to "Photos", "video" to "Videos")

@OptIn(ExperimentalMaterial3Api::class, ExperimentalFoundationApi::class)
@Composable
fun PhotosScreen(
    items: List<ApiItem>,
    total: Int,
    query: String,
    kind: String,
    shown: PhotosListing,
    loading: Boolean,
    loadingMore: Boolean,
    refreshing: Boolean,
    hasMore: Boolean,
    localAlbums: List<ApiAlbum>,
    vaultAlbums: List<ApiVaultAlbum>,
    vaultUnlocked: Boolean,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onQueryChange: (String) -> Unit,
    onKindChange: (String) -> Unit,
    onRefresh: () -> Unit,
    onLoadMore: () -> Unit,
    onOpenItem: (index: Int) -> Unit,
    onDownloadSelection: (List<ApiItem>) -> Unit,
    onAddSelectionToLocalAlbum: (albumId: String, mediaKeys: List<String>) -> Unit,
    onCreateLocalAlbumAndAdd: (title: String, mediaKeys: List<String>) -> Unit,
    onSendSelectionToVault: (mediaKeys: List<String>, mode: String, notes: String, tags: String, albumId: String) -> Unit
) {
    val gridState = key(kind, shown) { rememberLazyGridState() }
    var selectedKeys by remember { mutableStateOf<Set<String>>(emptySet()) }
    val selectionMode = selectedKeys.isNotEmpty()
    var showLocalAlbumDialog by remember { mutableStateOf(false) }
    var showVaultDialog by remember { mutableStateOf(false) }

    LoadMoreNearTheEnd(
        gridState,
        loadedCount = items.size,
        hasMore = hasMore,
        firstPageLoading = loading || refreshing,
        onLoadMore = onLoadMore
    )

    Scaffold(
        topBar = {
            if (selectionMode) {
                TopAppBar(
                    navigationIcon = {
                        IconButton(onClick = { selectedKeys = emptySet() }) {
                            Icon(Icons.Rounded.Close, contentDescription = "Clear selection")
                        }
                    },
                    title = { Text("${selectedKeys.size} selected") },
                    actions = {
                        IconButton(onClick = {
                            val selected = items.filter { it.mediaKey in selectedKeys }
                            onDownloadSelection(selected)
                            selectedKeys = emptySet()
                        }) {
                            Icon(Icons.Rounded.Download, contentDescription = "Download selection")
                        }
                        IconButton(onClick = { showLocalAlbumDialog = true }) {
                            Icon(Icons.Rounded.FolderCopy, contentDescription = "Add to local album")
                        }
                        IconButton(onClick = { showVaultDialog = true }) {
                            Icon(Icons.Rounded.Lock, contentDescription = "Copy or move to Vault")
                        }
                    }
                )
            } else {
                Column {
                    TopAppBar(
                        title = {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(8.dp)
                            ) {
                                Text("Photos", fontWeight = FontWeight.SemiBold)
                                if (total > 0) {
                                    Text(
                                        text = "$total",
                                        style = MaterialTheme.typography.labelMedium,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant
                                    )
                                }
                            }
                        }
                    )
                    OutlinedTextField(
                        value = query,
                        onValueChange = onQueryChange,
                        placeholder = { Text("Search place or filename") },
                        leadingIcon = { Icon(Icons.Rounded.Search, contentDescription = null) },
                        trailingIcon = {
                            if (query.isNotEmpty()) {
                                IconButton(onClick = { onQueryChange("") }) {
                                    Icon(Icons.Rounded.Close, contentDescription = "Clear search")
                                }
                            }
                        },
                        singleLine = true,
                        shape = RoundedCornerShape(16.dp),
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = 12.dp)
                    )
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        photoKinds.forEach { (key, label) ->
                            FilterChip(
                                selected = kind == key,
                                onClick = { onKindChange(key) },
                                label = { Text(label) }
                            )
                        }
                    }
                }
            }
        }
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = refreshing,
            onRefresh = onRefresh,
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
        ) {
            if (loading && items.isEmpty()) {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
            } else if (items.isEmpty()) {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    Column(horizontalAlignment = Alignment.CenterHorizontally) {
                        Icon(
                            Icons.Rounded.AddPhotoAlternate,
                            contentDescription = null,
                            modifier = Modifier.size(48.dp),
                            tint = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                        Spacer(Modifier.height(8.dp))
                        Text(
                            text = when {
                                query.isNotBlank() -> "Nothing matches"
                                kind == "video" -> "No videos yet"
                                else -> "No photos yet"
                            },
                            style = MaterialTheme.typography.titleMedium
                        )
                    }
                }
            } else {
                LazyVerticalGrid(
                    columns = GridCells.Fixed(3),
                    state = gridState,
                    modifier = Modifier.fillMaxSize(),
                    horizontalArrangement = Arrangement.spacedBy(2.dp),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                    contentPadding = PaddingValues(bottom = 16.dp)
                ) {
                    itemsIndexed(items, key = { _, item -> item.mediaKey }) { index, item ->
                        val isSelected = item.mediaKey in selectedKeys
                        PhotoGridCell(
                            item = item,
                            imageUrl = resolveUrl(item.thumbUrl),
                            imageLoader = imageLoader,
                            selected = isSelected,
                            selectionMode = selectionMode,
                            onClick = {
                                if (selectionMode) {
                                    selectedKeys = if (isSelected) {
                                        selectedKeys - item.mediaKey
                                    } else {
                                        selectedKeys + item.mediaKey
                                    }
                                } else {
                                    onOpenItem(index)
                                }
                            },
                            onLongClick = {
                                selectedKeys = selectedKeys + item.mediaKey
                            }
                        )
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
        }
    }

    if (showLocalAlbumDialog) {
        PickLocalAlbumDialog(
            localAlbums = localAlbums,
            onPickAlbum = { albumId ->
                onAddSelectionToLocalAlbum(albumId, selectedKeys.toList())
                showLocalAlbumDialog = false
                selectedKeys = emptySet()
            },
            onCreateAndAdd = { title ->
                onCreateLocalAlbumAndAdd(title, selectedKeys.toList())
                showLocalAlbumDialog = false
                selectedKeys = emptySet()
            },
            onDismiss = { showLocalAlbumDialog = false }
        )
    }

    if (showVaultDialog) {
        SendToVaultDialog(
            itemCount = selectedKeys.size,
            vaultAlbums = vaultAlbums,
            vaultUnlocked = vaultUnlocked,
            onConfirm = { mode, notes, tags, albumId ->
                onSendSelectionToVault(selectedKeys.toList(), mode, notes, tags, albumId)
                showVaultDialog = false
                selectedKeys = emptySet()
            },
            onDismiss = { showVaultDialog = false }
        )
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
fun PhotoGridCell(
    item: ApiItem,
    imageUrl: String,
    imageLoader: ImageLoader,
    selected: Boolean,
    selectionMode: Boolean,
    onClick: () -> Unit,
    onLongClick: () -> Unit
) {
    val context = LocalContext.current
    Box(
        modifier = Modifier
            .aspectRatio(1f)
            .background(MaterialTheme.colorScheme.surfaceVariant)
            .combinedClickable(onClick = onClick, onLongClick = onLongClick)
    ) {
        AsyncImage(
            model = ImageRequest.Builder(context)
                .data(imageUrl)
                .crossfade(true)
                .build(),
            imageLoader = imageLoader,
            contentDescription = item.filename,
            contentScale = ContentScale.Crop,
            modifier = Modifier
                .fillMaxSize()
                .padding(if (selected) 4.dp else 0.dp)
                .clip(if (selected) RoundedCornerShape(8.dp) else RoundedCornerShape(0.dp))
        )

        if (item.isVideo) {
            Surface(
                color = Color.Black.copy(alpha = 0.6f),
                shape = RoundedCornerShape(6.dp),
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .padding(5.dp)
            ) {
                Icon(
                    imageVector = Icons.Rounded.PlayArrow,
                    contentDescription = "Video",
                    tint = Color.White,
                    modifier = Modifier
                        .padding(2.dp)
                        .size(16.dp)
                )
            }
        }

        if (item.isLocal) {
            Surface(
                color = Color(0xFF2563EB).copy(alpha = 0.85f),
                shape = RoundedCornerShape(6.dp),
                modifier = Modifier
                    .align(Alignment.BottomStart)
                    .padding(5.dp)
            ) {
                Text(
                    text = "Local",
                    style = MaterialTheme.typography.labelSmall,
                    color = Color.White,
                    modifier = Modifier.padding(horizontal = 5.dp, vertical = 1.dp)
                )
            }
        } else if (item.imageUrl.isNullOrBlank()) {
            Icon(
                imageVector = Icons.Rounded.CloudOff,
                contentDescription = "Not backed up yet",
                tint = Color.White.copy(alpha = 0.85f),
                modifier = Modifier
                    .align(Alignment.TopEnd)
                    .padding(5.dp)
                    .size(16.dp)
                    .background(Color.Black.copy(alpha = 0.5f), CircleShape)
                    .padding(2.dp)
            )
        }

        if (selectionMode) {
            Icon(
                imageVector = Icons.Rounded.CheckCircle,
                contentDescription = if (selected) "Selected" else "Not selected",
                tint = if (selected) MaterialTheme.colorScheme.primary else Color.White.copy(alpha = 0.6f),
                modifier = Modifier
                    .align(Alignment.TopStart)
                    .padding(6.dp)
                    .size(22.dp)
                    .background(if (selected) Color.White else Color.Black.copy(alpha = 0.35f), CircleShape)
            )
        }
    }
}

@Composable
fun PickLocalAlbumDialog(
    localAlbums: List<ApiAlbum>,
    onPickAlbum: (albumId: String) -> Unit,
    onCreateAndAdd: (title: String) -> Unit,
    onDismiss: () -> Unit
) {
    var newTitle by remember { mutableStateOf("") }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Add to local album") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                if (localAlbums.isEmpty()) {
                    Text(
                        text = "No local albums yet. Create one below:",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                } else {
                    LazyColumn(modifier = Modifier.height((localAlbums.size * 52).coerceAtMost(210).dp)) {
                        items(localAlbums, key = { it.id }) { album ->
                            Surface(
                                onClick = { onPickAlbum(album.id) },
                                shape = RoundedCornerShape(10.dp),
                                modifier = Modifier.fillMaxWidth()
                            ) {
                                Row(
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 12.dp),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                    verticalAlignment = Alignment.CenterVertically
                                ) {
                                    Text(album.title, style = MaterialTheme.typography.bodyLarge)
                                    Text(
                                        "${album.itemCount}",
                                        style = MaterialTheme.typography.labelMedium,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant
                                    )
                                }
                            }
                        }
                    }
                }
                OutlinedTextField(
                    value = newTitle,
                    onValueChange = { newTitle = it },
                    label = { Text("Or new local album") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
            }
        },
        confirmButton = {
            Button(
                onClick = { onCreateAndAdd(newTitle.trim()) },
                enabled = newTitle.isNotBlank()
            ) {
                Text("Create & add")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Cancel") }
        }
    )
}

@Composable
fun SendToVaultDialog(
    itemCount: Int,
    vaultAlbums: List<ApiVaultAlbum>,
    vaultUnlocked: Boolean,
    onConfirm: (mode: String, notes: String, tags: String, albumId: String) -> Unit,
    onDismiss: () -> Unit
) {
    var mode by remember { mutableStateOf("copy") }
    var notes by remember { mutableStateOf("") }
    var tags by remember { mutableStateOf("") }
    var selectedAlbumId by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = {
            Text(if (itemCount == 1) "Send to Vault" else "Send $itemCount items to Vault")
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        RadioButton(selected = mode == "copy", onClick = { mode = "copy" })
                        Text("Copy")
                    }
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        RadioButton(selected = mode == "move", onClick = { mode = "move" })
                        Text("Move")
                    }
                }
                if (mode == "move") {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer,
                        shape = RoundedCornerShape(10.dp),
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Text(
                            text = "Removes the local plaintext copy from gpb. The unencrypted original stays in Google Photos until you delete it there and empty Google's bin.",
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onErrorContainer,
                            modifier = Modifier.padding(10.dp)
                        )
                    }
                }
                if (vaultUnlocked && vaultAlbums.isNotEmpty()) {
                    Text(
                        "Vault album (optional)",
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                    Row(
                        modifier = Modifier.horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(6.dp)
                    ) {
                        FilterChip(
                            selected = selectedAlbumId.isEmpty(),
                            onClick = { selectedAlbumId = "" },
                            label = { Text("None") }
                        )
                        vaultAlbums.forEach { va ->
                            FilterChip(
                                selected = selectedAlbumId == va.id,
                                onClick = { selectedAlbumId = va.id },
                                label = { Text(va.name) }
                            )
                        }
                    }
                }
                OutlinedTextField(
                    value = notes,
                    onValueChange = { notes = it },
                    label = { Text("Notes (optional)") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = tags,
                    onValueChange = { tags = it },
                    label = { Text("Tags, comma-separated (optional)") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
            }
        },
        confirmButton = {
            Button(onClick = { onConfirm(mode, notes, tags, selectedAlbumId) }) {
                Text(if (mode == "move") "Move to Vault" else "Copy to Vault")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Cancel") }
        }
    )
}
