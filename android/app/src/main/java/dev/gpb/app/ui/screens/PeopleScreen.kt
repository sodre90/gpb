package dev.gpb.app.ui.screens

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.CloudOff
import androidx.compose.material.icons.rounded.People
import androidx.compose.material.icons.rounded.Person
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedCard
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.request.CachePolicy
import coil.request.ImageRequest
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.data.PeopleSuggestion
import dev.gpb.app.state.PeopleBrowser
import dev.gpb.app.state.PeopleState
import dev.gpb.app.ui.components.ConfirmDialog
import dev.gpb.app.ui.components.MessageBlock

val ApiPerson.displayName: String get() = name.ifBlank { "Unnamed person" }

val ApiPerson.photoCount: String get() = if (photos == 1) "1 photo" else "$photos photos"

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PeopleScreen(
    state: PeopleState,
    people: PeopleBrowser,
    gridState: LazyGridState,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String
) {
    BackHandler(onBack = people::close)
    var mergeToConfirm by remember { mutableStateOf<PeopleSuggestion?>(null) }
    val merge = { suggestion: PeopleSuggestion ->
        people.merge(suggestion.survivor.id, suggestion.absorbed.id)
    }

    Scaffold(
        topBar = {
            TopAppBar(
                navigationIcon = {
                    IconButton(onClick = people::close) {
                        Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                    }
                },
                title = { Text("People", fontWeight = FontWeight.SemiBold) }
            )
        }
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = state.loading && state.loaded,
            onRefresh = people::reload,
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
        ) {
            when {
                state.loaded -> LazyVerticalGrid(
                    columns = GridCells.Adaptive(minSize = 104.dp),
                    state = gridState,
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(12.dp),
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    item(span = { GridItemSpan(maxLineSpan) }) {
                        ShowHiddenSwitch(state.showHidden, people::setShowHidden)
                    }
                    if (state.suggestions.isNotEmpty()) {
                        item(span = { GridItemSpan(maxLineSpan) }) {
                            Suggestions(
                                suggestions = state.suggestions,
                                enabled = !state.changing,
                                imageLoader = imageLoader,
                                resolveUrl = resolveUrl,
                                onOpen = people::openPerson,
                                onSame = { if (it.losesAName) mergeToConfirm = it else merge(it) },
                                onDifferent = people::keepApart
                            )
                        }
                    }
                    if (state.shownPeople.isEmpty()) {
                        item(span = { GridItemSpan(maxLineSpan) }) { NoPeople(state) }
                    }
                    items(state.shownPeople, key = { it.id }) { person ->
                        PersonCell(person, imageLoader, resolveUrl, onClick = { people.openPerson(person) })
                    }
                }
                state.loading -> Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
                else -> MessageBlock(
                    icon = Icons.Rounded.CloudOff,
                    title = "Could not load people",
                    actionLabel = "Try again",
                    onAction = people::reload,
                    modifier = Modifier.fillMaxSize()
                )
            }
        }
    }

    mergeToConfirm?.let { suggestion ->
        ConfirmDialog(
            title = "Merge them?",
            message = "They will be called ${suggestion.survivor.name}. " +
                "The name ${suggestion.absorbed.name} is dropped. This cannot be undone.",
            confirmText = "Merge",
            onConfirm = {
                merge(suggestion)
                mergeToConfirm = null
            },
            onDismiss = { mergeToConfirm = null }
        )
    }
}

/**
 * A round cover, with a silhouette behind it for a person who has none or whose cover will not load.
 * It is never written to the phone's storage: the photo it was cut from may move to the vault.
 */
@Composable
fun PersonCover(
    person: ApiPerson,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    modifier: Modifier = Modifier
) {
    Box(
        modifier = modifier
            .aspectRatio(1f)
            .clip(CircleShape)
            .background(MaterialTheme.colorScheme.surfaceVariant),
        contentAlignment = Alignment.Center
    ) {
        Icon(
            Icons.Rounded.Person,
            contentDescription = null,
            modifier = Modifier.fillMaxSize(0.55f),
            tint = MaterialTheme.colorScheme.onSurfaceVariant
        )
        person.coverUrl?.takeIf { it.isNotBlank() }?.let { coverUrl ->
            AsyncImage(
                model = ImageRequest.Builder(LocalContext.current)
                    .data(resolveUrl(coverUrl))
                    .diskCachePolicy(CachePolicy.DISABLED)
                    .crossfade(true)
                    .build(),
                imageLoader = imageLoader,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize()
            )
        }
    }
}

@Composable
fun PersonCell(
    person: ApiPerson,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    showPhotoCount: Boolean = true
) {
    Column(
        modifier = modifier
            .clip(RoundedCornerShape(12.dp))
            .clickable(onClickLabel = "Show their photos", role = Role.Button, onClick = onClick)
            .padding(4.dp),
        horizontalAlignment = Alignment.CenterHorizontally
    ) {
        PersonCover(
            person,
            imageLoader,
            resolveUrl,
            Modifier
                .fillMaxWidth()
                .alpha(if (person.hidden) 0.5f else 1f)
        )
        Text(
            text = person.displayName,
            style = MaterialTheme.typography.bodyMedium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis
        )
        if (showPhotoCount) {
            Text(
                text = if (person.hidden) "${person.photoCount} · hidden" else person.photoCount,
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1
            )
        }
    }
}

@Composable
private fun ShowHiddenSwitch(showHidden: Boolean, onChange: (Boolean) -> Unit) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .toggleable(value = showHidden, role = Role.Switch, onValueChange = onChange)
            .heightIn(min = 48.dp),
        verticalAlignment = Alignment.CenterVertically
    ) {
        Text("Show hidden", modifier = Modifier.weight(1f))
        Switch(checked = showHidden, onCheckedChange = null)
    }
}

@Composable
private fun Suggestions(
    suggestions: List<PeopleSuggestion>,
    enabled: Boolean,
    imageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onOpen: (ApiPerson) -> Unit,
    onSame: (PeopleSuggestion) -> Unit,
    onDifferent: (PeopleSuggestion) -> Unit
) {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Text("Are these the same person?", style = MaterialTheme.typography.titleMedium)
        LazyRow(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            items(suggestions, key = { it.key }) { suggestion ->
                OutlinedCard(modifier = Modifier.width(240.dp)) {
                    Column(
                        modifier = Modifier.padding(12.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            listOf(suggestion.a, suggestion.b).forEach { person ->
                                PersonCell(
                                    person,
                                    imageLoader,
                                    resolveUrl,
                                    onClick = { onOpen(person) },
                                    modifier = Modifier.weight(1f)
                                )
                            }
                        }
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            OutlinedButton(
                                onClick = { onDifferent(suggestion) },
                                enabled = enabled,
                                modifier = Modifier
                                    .weight(1f)
                                    .semantics { contentDescription = "No, they are different people" }
                            ) {
                                Text("No")
                            }
                            Button(
                                onClick = { onSame(suggestion) },
                                enabled = enabled,
                                modifier = Modifier
                                    .weight(1f)
                                    .semantics { contentDescription = "Yes, merge them" }
                            ) {
                                Text("Yes")
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun NoPeople(state: PeopleState) {
    val lookedAt = "The server has looked for faces in ${state.scanned} of ${state.library} items."
    MessageBlock(
        icon = Icons.Rounded.People,
        title = if (state.showHidden) "No people found yet" else "No people to show yet",
        body = if (state.showHidden) lookedAt else "$lookedAt Anyone you have hidden appears with Show hidden.",
        modifier = Modifier.fillMaxWidth()
    )
}
