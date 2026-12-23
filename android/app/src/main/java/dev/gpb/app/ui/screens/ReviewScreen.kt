package dev.gpb.app.ui.screens

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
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
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.DeleteSweep
import androidx.compose.material.icons.rounded.Link
import androidx.compose.material.icons.rounded.OpenInFull
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.RadioButtonUnchecked
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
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
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.request.ImageRequest
import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ReviewGroup
import dev.gpb.app.data.ReviewResponse

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ReviewScreen(
    review: ReviewResponse?,
    loading: Boolean,
    busy: Boolean,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onBack: () -> Unit,
    onRefresh: () -> Unit,
    onResolve: (decision: String, mediaKeys: List<String>) -> Unit,
    onRemoveCopies: () -> Unit,
    onLinkCopies: () -> Unit,
    onOpenItems: (items: List<ApiItem>, index: Int) -> Unit
) {
    BackHandler(onBack = onBack)

    var showRemoveCopiesConfirm by remember { mutableStateOf(false) }

    // Selection maps keyed by "new:<albumId>" or "gone:<albumId>"; items start selected.
    val selections = remember { mutableStateMapOf<String, Set<String>>() }

    LaunchedEffect(review) {
        if (review == null) return@LaunchedEffect
        val validGroupIds = buildSet {
            review.new.forEach { add("new:${it.albumId}") }
            review.gone.forEach { add("gone:${it.albumId}") }
        }
        selections.keys.toList().filterNot { it in validGroupIds }.forEach { selections.remove(it) }

        review.new.forEach { group ->
            val key = "new:${group.albumId}"
            val available = group.items.map { it.mediaKey }.toSet()
            val existing = selections[key]
            selections[key] = if (existing == null) available else existing.intersect(available)
        }
        review.gone.forEach { group ->
            val key = "gone:${group.albumId}"
            val available = group.items.map { it.mediaKey }.toSet()
            val existing = selections[key]
            selections[key] = if (existing == null) available else existing.intersect(available)
        }
    }

    val isEmpty = review != null &&
        review.new.isEmpty() &&
        review.gone.isEmpty() &&
        review.copies.count == 0 &&
        review.linking.separate == 0

    Scaffold(
        topBar = {
            TopAppBar(
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                    }
                },
                title = { Text("Review", fontWeight = FontWeight.SemiBold) },
                actions = {
                    IconButton(onClick = onRefresh, enabled = !loading && !busy) {
                        Icon(Icons.Rounded.Refresh, contentDescription = "Refresh review queue")
                    }
                }
            )
        }
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = loading,
            onRefresh = onRefresh,
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
        ) {
            when {
                review == null && loading -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                }

                review == null -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(12.dp),
                            modifier = Modifier.padding(24.dp)
                        ) {
                            Text("Could not load the review queue.", style = MaterialTheme.typography.titleMedium)
                            OutlinedButton(onClick = onRefresh) {
                                Text("Try again")
                            }
                        }
                    }
                }

                isEmpty -> {
                    LazyColumn(
                        modifier = Modifier.fillMaxSize(),
                        contentPadding = PaddingValues(24.dp)
                    ) {
                        item {
                            Column(
                                modifier = Modifier
                                    .fillParentMaxHeight(0.75f)
                                    .fillMaxWidth(),
                                horizontalAlignment = Alignment.CenterHorizontally,
                                verticalArrangement = Arrangement.Center
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.CheckCircle,
                                    contentDescription = null,
                                    tint = MaterialTheme.colorScheme.primary,
                                    modifier = Modifier.size(64.dp)
                                )
                                Spacer(Modifier.height(16.dp))
                                Text(
                                    text = "All caught up",
                                    style = MaterialTheme.typography.headlineSmall,
                                    fontWeight = FontWeight.SemiBold
                                )
                                Spacer(Modifier.height(8.dp))
                                Text(
                                    text = "New photos in picked albums and items gone from Google appear here.",
                                    style = MaterialTheme.typography.bodyMedium,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    textAlign = TextAlign.Center
                                )
                            }
                        }
                    }
                }

                else -> {
                    LazyColumn(
                        modifier = Modifier.fillMaxSize(),
                        contentPadding = PaddingValues(16.dp),
                        verticalArrangement = Arrangement.spacedBy(16.dp)
                    ) {
                        if (review.new.isNotEmpty()) {
                            item {
                                Text(
                                    text = "New items in picked albums",
                                    style = MaterialTheme.typography.titleMedium,
                                    fontWeight = FontWeight.SemiBold
                                )
                            }
                            items(review.new, key = { "new:${it.albumId}" }) { group ->
                                val mapKey = "new:${group.albumId}"
                                val selected = selections[mapKey] ?: group.items.map { it.mediaKey }.toSet()
                                ReviewGroupCard(
                                    group = group,
                                    countLabel = if (group.items.size == 1) "1 new item" else "${group.items.size} new items",
                                    selectedKeys = selected,
                                    busy = busy,
                                    imageLoader = imageLoader,
                                    resolveUrl = resolveUrl,
                                    onToggleKey = { key ->
                                        selections[mapKey] = if (key in selected) selected - key else selected + key
                                    },
                                    onSelectAll = {
                                        selections[mapKey] = group.items.map { it.mediaKey }.toSet()
                                    },
                                    onClear = {
                                        selections[mapKey] = emptySet()
                                    },
                                    onOpenItem = { idx -> onOpenItems(group.items, idx) },
                                    primaryActionLabel = "Approve selected",
                                    onPrimaryAction = {
                                        onResolve("approve", selected.toList())
                                    },
                                    secondaryActionLabel = "Dismiss",
                                    onSecondaryAction = {
                                        onResolve("dismiss", selected.toList())
                                    }
                                )
                            }
                        }

                        if (review.gone.isNotEmpty()) {
                            item {
                                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                    Text(
                                        text = "Gone from Google",
                                        style = MaterialTheme.typography.titleMedium,
                                        fontWeight = FontWeight.SemiBold
                                    )
                                    Text(
                                        text = "Google no longer lists these items. Any copies already downloaded stay safe on disk.",
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant
                                    )
                                }
                            }
                            items(review.gone, key = { "gone:${it.albumId}" }) { group ->
                                val mapKey = "gone:${group.albumId}"
                                val selected = selections[mapKey] ?: group.items.map { it.mediaKey }.toSet()
                                ReviewGroupCard(
                                    group = group,
                                    countLabel = if (group.items.size == 1) "1 item gone" else "${group.items.size} items gone",
                                    selectedKeys = selected,
                                    busy = busy,
                                    imageLoader = imageLoader,
                                    resolveUrl = resolveUrl,
                                    onToggleKey = { key ->
                                        selections[mapKey] = if (key in selected) selected - key else selected + key
                                    },
                                    onSelectAll = {
                                        selections[mapKey] = group.items.map { it.mediaKey }.toSet()
                                    },
                                    onClear = {
                                        selections[mapKey] = emptySet()
                                    },
                                    onOpenItem = { idx -> onOpenItems(group.items, idx) },
                                    primaryActionLabel = "Acknowledge selected",
                                    onPrimaryAction = {
                                        onResolve("acknowledge", selected.toList())
                                    },
                                    secondaryActionLabel = null,
                                    onSecondaryAction = null
                                )
                            }
                        }

                        if (review.copies.count > 0) {
                            item {
                                val copies = review.copies
                                ElevatedCard(
                                    shape = RoundedCornerShape(20.dp),
                                    modifier = Modifier.fillMaxWidth()
                                ) {
                                    Column(
                                        modifier = Modifier.padding(18.dp),
                                        verticalArrangement = Arrangement.spacedBy(12.dp)
                                    ) {
                                        Row(
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.spacedBy(10.dp)
                                        ) {
                                            Icon(
                                                Icons.Rounded.DeleteSweep,
                                                contentDescription = null,
                                                tint = MaterialTheme.colorScheme.error
                                            )
                                            Column(modifier = Modifier.weight(1f)) {
                                                Text(
                                                    text = "Written-off duplicate copies",
                                                    style = MaterialTheme.typography.titleMedium
                                                )
                                                Text(
                                                    text = "${copies.count} written-off file${if (copies.count == 1) "" else "s"} · ${copies.sizeLabel}",
                                                    style = MaterialTheme.typography.bodySmall,
                                                    color = MaterialTheme.colorScheme.onSurfaceVariant
                                                )
                                            }
                                        }

                                        if (copies.items.isNotEmpty()) {
                                            val context = LocalContext.current
                                            LazyRow(
                                                horizontalArrangement = Arrangement.spacedBy(8.dp)
                                            ) {
                                                itemsIndexed(
                                                    copies.items,
                                                    key = { _, item -> item.mediaKey }
                                                ) { idx, item ->
                                                    val url = resolveUrl(item.thumbUrl)
                                                    Box(
                                                        modifier = Modifier
                                                            .size(76.dp)
                                                            .clip(RoundedCornerShape(10.dp))
                                                            .background(MaterialTheme.colorScheme.surfaceVariant)
                                                            .clickable { onOpenItems(copies.items, idx) }
                                                    ) {
                                                        AsyncImage(
                                                            model = ImageRequest.Builder(context)
                                                                .data(url)
                                                                .crossfade(true)
                                                                .build(),
                                                            imageLoader = imageLoader,
                                                            contentDescription = item.filename,
                                                            contentScale = ContentScale.Crop,
                                                            modifier = Modifier.fillMaxSize()
                                                        )
                                                    }
                                                }
                                            }
                                        }

                                        Text(
                                            text = "Each kept copy is re-hashed on disk before removing its written-off twin. If a kept copy fails verification, both files stay untouched.",
                                            style = MaterialTheme.typography.bodySmall,
                                            color = MaterialTheme.colorScheme.onSurfaceVariant
                                        )

                                        FilledTonalButton(
                                            onClick = { showRemoveCopiesConfirm = true },
                                            enabled = !busy,
                                            colors = ButtonDefaults.filledTonalButtonColors(
                                                containerColor = MaterialTheme.colorScheme.errorContainer,
                                                contentColor = MaterialTheme.colorScheme.onErrorContainer
                                            ),
                                            shape = RoundedCornerShape(14.dp),
                                            modifier = Modifier.fillMaxWidth()
                                        ) {
                                            Text(
                                                text = "Remove ${copies.count} written-off file${if (copies.count == 1) "" else "s"}"
                                            )
                                        }
                                    }
                                }
                            }
                        }

                        if (review.linking.separate > 0) {
                            item {
                                val linking = review.linking
                                ElevatedCard(
                                    shape = RoundedCornerShape(20.dp),
                                    modifier = Modifier.fillMaxWidth()
                                ) {
                                    Column(
                                        modifier = Modifier.padding(18.dp),
                                        verticalArrangement = Arrangement.spacedBy(12.dp)
                                    ) {
                                        Row(
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.spacedBy(10.dp)
                                        ) {
                                            Icon(
                                                Icons.Rounded.Link,
                                                contentDescription = null,
                                                tint = MaterialTheme.colorScheme.primary
                                            )
                                            Column(modifier = Modifier.weight(1f)) {
                                                Text(
                                                    text = "Separate copies to hardlink",
                                                    style = MaterialTheme.typography.titleMedium
                                                )
                                                Text(
                                                    text = "${linking.photos} photo${if (linking.photos == 1) "" else "s"} · ${linking.separate} extra file${if (linking.separate == 1) "" else "s"} · ${linking.sizeLabel} reclaimable",
                                                    style = MaterialTheme.typography.bodySmall,
                                                    color = MaterialTheme.colorScheme.onSurfaceVariant
                                                )
                                            }
                                        }

                                        Text(
                                            text = "Both copies are verified byte-for-byte before replacing the duplicate with a hardlink.",
                                            style = MaterialTheme.typography.bodySmall,
                                            color = MaterialTheme.colorScheme.onSurfaceVariant
                                        )

                                        if (linking.activity.isNotBlank()) {
                                            Surface(
                                                color = MaterialTheme.colorScheme.secondaryContainer,
                                                shape = RoundedCornerShape(10.dp),
                                                modifier = Modifier.fillMaxWidth()
                                            ) {
                                                Text(
                                                    text = "Waiting while ${linking.activity} is in progress.",
                                                    style = MaterialTheme.typography.bodySmall,
                                                    color = MaterialTheme.colorScheme.onSecondaryContainer,
                                                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp)
                                                )
                                            }
                                        } else {
                                            Button(
                                                onClick = onLinkCopies,
                                                enabled = !busy,
                                                shape = RoundedCornerShape(14.dp),
                                                modifier = Modifier.fillMaxWidth()
                                            ) {
                                                Text("Link copies now")
                                            }
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    if (showRemoveCopiesConfirm && review != null) {
        val copies = review.copies
        AlertDialog(
            onDismissRequest = { showRemoveCopiesConfirm = false },
            title = { Text("Remove duplicate copies?") },
            text = {
                Text(
                    "This removes ${copies.count} written-off file${if (copies.count == 1) "" else "s"} (${copies.sizeLabel}) after re-hashing each kept copy on disk. Any file whose kept copy fails verification is left alone."
                )
            },
            confirmButton = {
                Button(
                    onClick = {
                        showRemoveCopiesConfirm = false
                        onRemoveCopies()
                    },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = MaterialTheme.colorScheme.error,
                        contentColor = MaterialTheme.colorScheme.onError
                    )
                ) {
                    Text("Remove")
                }
            },
            dismissButton = {
                TextButton(onClick = { showRemoveCopiesConfirm = false }) {
                    Text("Cancel")
                }
            }
        )
    }
}

@Composable
private fun ReviewGroupCard(
    group: ReviewGroup,
    countLabel: String,
    selectedKeys: Set<String>,
    busy: Boolean,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onToggleKey: (String) -> Unit,
    onSelectAll: () -> Unit,
    onClear: () -> Unit,
    onOpenItem: (index: Int) -> Unit,
    primaryActionLabel: String,
    onPrimaryAction: () -> Unit,
    secondaryActionLabel: String?,
    onSecondaryAction: (() -> Unit)?
) {
    val context = LocalContext.current
    val rows = remember(group.items) { group.items.chunked(3) }

    ElevatedCard(
        shape = RoundedCornerShape(20.dp),
        modifier = Modifier.fillMaxWidth()
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = group.title.ifBlank { group.albumId },
                        style = MaterialTheme.typography.titleMedium,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis
                    )
                    Text(
                        text = "$countLabel · ${selectedKeys.size} selected",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }
            }

            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                rows.forEachIndexed { rowIdx, rowItems ->
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(6.dp)
                    ) {
                        rowItems.forEachIndexed { colIdx, item ->
                            val itemIdx = rowIdx * 3 + colIdx
                            val isSelected = item.mediaKey in selectedKeys
                            Box(
                                modifier = Modifier
                                    .weight(1f)
                                    .aspectRatio(1f)
                                    .clip(RoundedCornerShape(10.dp))
                                    .background(MaterialTheme.colorScheme.surfaceVariant)
                                    .then(
                                        if (isSelected) {
                                            Modifier.border(
                                                width = 2.5.dp,
                                                color = MaterialTheme.colorScheme.primary,
                                                shape = RoundedCornerShape(10.dp)
                                            )
                                        } else {
                                            Modifier
                                        }
                                    )
                                    .clickable { onToggleKey(item.mediaKey) }
                            ) {
                                AsyncImage(
                                    model = ImageRequest.Builder(context)
                                        .data(resolveUrl(item.thumbUrl))
                                        .crossfade(true)
                                        .build(),
                                    imageLoader = imageLoader,
                                    contentDescription = item.filename,
                                    contentScale = ContentScale.Crop,
                                    modifier = Modifier.fillMaxSize()
                                )

                                if (isSelected) {
                                    Box(
                                        modifier = Modifier
                                            .fillMaxSize()
                                            .background(MaterialTheme.colorScheme.primary.copy(alpha = 0.16f))
                                    )
                                }

                                Icon(
                                    imageVector = if (isSelected) Icons.Rounded.CheckCircle else Icons.Rounded.RadioButtonUnchecked,
                                    contentDescription = if (isSelected) "Selected" else "Not selected",
                                    tint = if (isSelected) MaterialTheme.colorScheme.primary else Color.White,
                                    modifier = Modifier
                                        .align(Alignment.TopStart)
                                        .padding(6.dp)
                                        .size(22.dp)
                                        .background(Color.Black.copy(alpha = 0.35f), CircleShape)
                                )

                                if (item.isVideo) {
                                    Box(
                                        modifier = Modifier
                                            .align(Alignment.BottomStart)
                                            .padding(6.dp)
                                            .size(22.dp)
                                            .background(Color.Black.copy(alpha = 0.55f), CircleShape),
                                        contentAlignment = Alignment.Center
                                    ) {
                                        Icon(
                                            imageVector = Icons.Rounded.PlayArrow,
                                            contentDescription = "Video",
                                            tint = Color.White,
                                            modifier = Modifier.size(14.dp)
                                        )
                                    }
                                }

                                IconButton(
                                    onClick = { onOpenItem(itemIdx) },
                                    modifier = Modifier
                                        .align(Alignment.BottomEnd)
                                        .padding(2.dp)
                                        .size(28.dp)
                                        .background(Color.Black.copy(alpha = 0.5f), CircleShape)
                                ) {
                                    Icon(
                                        imageVector = Icons.Rounded.OpenInFull,
                                        contentDescription = "Open full screen",
                                        tint = Color.White,
                                        modifier = Modifier.size(14.dp)
                                    )
                                }
                            }
                        }
                        repeat(3 - rowItems.size) {
                            Spacer(modifier = Modifier.weight(1f))
                        }
                    }
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                TextButton(
                    onClick = onSelectAll,
                    enabled = !busy && selectedKeys.size < group.items.size
                ) {
                    Text("Select all")
                }
                TextButton(
                    onClick = onClear,
                    enabled = !busy && selectedKeys.isNotEmpty()
                ) {
                    Text("Clear")
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                Button(
                    onClick = onPrimaryAction,
                    enabled = !busy && selectedKeys.isNotEmpty(),
                    shape = RoundedCornerShape(14.dp),
                    modifier = Modifier.weight(1f)
                ) {
                    Text(primaryActionLabel, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                if (secondaryActionLabel != null && onSecondaryAction != null) {
                    OutlinedButton(
                        onClick = onSecondaryAction,
                        enabled = !busy && selectedKeys.isNotEmpty(),
                        shape = RoundedCornerShape(14.dp)
                    ) {
                        Text(secondaryActionLabel)
                    }
                }
            }
        }
    }
}
