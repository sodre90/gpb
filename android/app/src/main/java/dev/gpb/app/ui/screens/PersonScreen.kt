package dev.gpb.app.ui.screens

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.CloudOff
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.state.PeopleBrowser
import dev.gpb.app.state.PeopleState
import dev.gpb.app.state.PersonPhotos
import dev.gpb.app.ui.components.ConfirmDialog
import dev.gpb.app.ui.components.LoadMoreNearTheEnd
import dev.gpb.app.ui.components.MessageBlock
import dev.gpb.app.ui.components.TextPromptDialog

private const val LONGEST_NAME = 100

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PersonScreen(
    state: PeopleState,
    page: PersonPhotos,
    people: PeopleBrowser,
    gridState: LazyGridState,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onOpenItem: (index: Int) -> Unit
) {
    val person = page.person
    var picked by rememberPickedAmong(page.photos, person.id, page.kind)
    val selected = remember(picked, page.photos) { picked.stillAmong(page.photos) }
    var renaming by remember(person.id) { mutableStateOf(false) }
    var choosingWhomToMergeInto by remember(person.id) { mutableStateOf(false) }
    var mergeTarget by remember(person.id) { mutableStateOf<ApiPerson?>(null) }

    BackHandler {
        if (selected.isEmpty()) people.closePerson() else picked = emptySet()
    }
    LoadMoreNearTheEnd(
        gridState,
        loadedCount = page.photos.size,
        hasMore = page.hasMore,
        firstPageLoading = page.loading || page.refreshing || state.changing,
        onLoadMore = { people.loadPhotos(reset = false) }
    )

    Scaffold(
        topBar = {
            if (selected.isEmpty()) {
                TopAppBar(
                    navigationIcon = {
                        IconButton(onClick = people::closePerson) {
                            Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                        }
                    },
                    title = {
                        Text(
                            text = person.displayName,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis
                        )
                    }
                )
            } else {
                TopAppBar(
                    navigationIcon = {
                        IconButton(onClick = { picked = emptySet() }) {
                            Icon(Icons.Rounded.Close, contentDescription = "Clear selection")
                        }
                    },
                    title = { Text("${selected.size} selected", maxLines = 1) },
                    actions = {
                        TextButton(
                            onClick = { people.removeFromPerson(person.id, selected) },
                            enabled = !state.changing
                        ) {
                            Text("Not this person")
                        }
                    }
                )
            }
        }
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = page.refreshing,
            onRefresh = { people.loadPhotos(reset = true, pullToRefresh = true) },
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
        ) {
            LazyVerticalGrid(
                columns = GridCells.Fixed(3),
                state = gridState,
                modifier = Modifier.fillMaxSize(),
                horizontalArrangement = Arrangement.spacedBy(2.dp),
                verticalArrangement = Arrangement.spacedBy(2.dp),
                contentPadding = PaddingValues(bottom = 16.dp)
            ) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    PersonHeader(
                        page = page,
                        enabled = !state.changing,
                        imageLoader = imageLoader,
                        resolveUrl = resolveUrl,
                        onRename = { renaming = true },
                        onToggleHidden = { people.setHidden(person.id, !person.hidden) },
                        onMerge = { choosingWhomToMergeInto = true },
                        onKindChange = people::setKind
                    )
                }
                when {
                    page.photos.isNotEmpty() -> selectablePhotoCells(
                        items = page.photos,
                        selectedKeys = selected,
                        imageLoader = imageLoader,
                        resolveUrl = resolveUrl,
                        onSelectionChange = { picked = it },
                        onOpen = onOpenItem
                    )
                    else -> item(span = { GridItemSpan(maxLineSpan) }) {
                        NoPhotosOfPerson(page, onTryAgain = { people.loadPhotos(reset = true) })
                    }
                }
                if (page.loadingMore) {
                    loadingMoreRow()
                }
            }
        }
    }

    if (renaming) {
        TextPromptDialog(
            title = if (person.name.isBlank()) "Name this person" else "Rename",
            label = "Name",
            initialValue = person.name,
            supportingText = if (person.name.isBlank()) null else "Leave it empty to take the name away.",
            allowBlank = person.name.isNotBlank(),
            maxLength = LONGEST_NAME,
            onConfirm = { name ->
                people.rename(person.id, name)
                renaming = false
            },
            onDismiss = { renaming = false }
        )
    }

    if (choosingWhomToMergeInto) {
        PickPersonDialog(
            candidates = state.shownPeople.filter { it.id != person.id },
            imageLoader = imageLoader,
            resolveUrl = resolveUrl,
            onPick = {
                mergeTarget = it
                choosingWhomToMergeInto = false
            },
            onDismiss = { choosingWhomToMergeInto = false }
        )
    }

    mergeTarget?.let { target ->
        ConfirmDialog(
            title = "Merge into ${target.name.ifBlank { "an unnamed person" }}?",
            message = mergeWarning(person, target),
            confirmText = "Merge",
            onConfirm = {
                people.merge(survivorId = target.id, otherId = person.id)
                mergeTarget = null
            },
            onDismiss = { mergeTarget = null }
        )
    }
}

private fun mergeWarning(leaving: ApiPerson, staying: ApiPerson): String {
    val whatHappensToTheName = when {
        leaving.name.isBlank() || leaving.name == staying.name -> ""
        staying.name.isBlank() -> " They will be called ${leaving.name}."
        else -> " The name ${leaving.name} is dropped."
    }
    val whatMoves = if (leaving.photos == 1) "Their one photo moves over." else "All ${leaving.photos} photos move over."
    return "$whatMoves$whatHappensToTheName This cannot be undone."
}

@Composable
private fun PersonHeader(
    page: PersonPhotos,
    enabled: Boolean,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onRename: () -> Unit,
    onToggleHidden: () -> Unit,
    onMerge: () -> Unit,
    onKindChange: (String) -> Unit
) {
    val person = page.person
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(16.dp)
        ) {
            PersonCover(person, imageLoader, resolveUrl, Modifier.size(72.dp))
            Column {
                Text(person.photoCount, style = MaterialTheme.typography.titleMedium)
                if (person.hidden) {
                    Text(
                        text = "Hidden from the People screen",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }
            }
        }
        Row(
            modifier = Modifier.horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            OutlinedButton(onClick = onRename, enabled = enabled) {
                Text(if (person.name.isBlank()) "Add a name" else "Rename")
            }
            OutlinedButton(onClick = onToggleHidden, enabled = enabled) {
                Text(if (person.hidden) "Show again" else "Hide")
            }
            OutlinedButton(onClick = onMerge, enabled = enabled) {
                Text("Merge…")
            }
        }
        KindChips(page.kind, onKindChange)
        Text(
            text = "Press and hold a photo of somebody else to pick it out.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant
        )
    }
}

@Composable
private fun NoPhotosOfPerson(page: PersonPhotos, onTryAgain: () -> Unit) {
    when {
        page.loading -> Box(
            modifier = Modifier
                .fillMaxWidth()
                .padding(32.dp),
            contentAlignment = Alignment.Center
        ) {
            CircularProgressIndicator()
        }
        page.failed -> MessageBlock(
            icon = Icons.Rounded.CloudOff,
            title = "Could not load these photos",
            actionLabel = "Try again",
            onAction = onTryAgain,
            modifier = Modifier.fillMaxWidth()
        )
        else -> MessageBlock(
            icon = Icons.Rounded.Person,
            title = when (page.kind) {
                "video" -> "No videos of them"
                "photo" -> "No photos of them"
                else -> "Nothing of them here"
            },
            modifier = Modifier.fillMaxWidth()
        )
    }
}

@Composable
private fun PickPersonDialog(
    candidates: List<ApiPerson>,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onPick: (ApiPerson) -> Unit,
    onDismiss: () -> Unit
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Merge into…") },
        text = {
            if (candidates.isEmpty()) {
                Text("There is nobody else to merge with.")
            } else {
                LazyColumn(modifier = Modifier.heightIn(max = 360.dp)) {
                    items(candidates, key = { it.id }) { candidate ->
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable(role = Role.Button) { onPick(candidate) }
                                .heightIn(min = 56.dp)
                                .padding(vertical = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp)
                        ) {
                            PersonCover(candidate, imageLoader, resolveUrl, Modifier.size(48.dp))
                            Column {
                                Text(candidate.displayName, style = MaterialTheme.typography.bodyLarge)
                                Text(
                                    text = candidate.photoCount,
                                    style = MaterialTheme.typography.labelMedium,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant
                                )
                            }
                        }
                    }
                }
            }
        },
        confirmButton = {
            TextButton(onClick = onDismiss) { Text("Cancel") }
        }
    )
}
