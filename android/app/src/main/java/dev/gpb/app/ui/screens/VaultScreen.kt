package dev.gpb.app.ui.screens

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.PersistableBundle
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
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
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.AddPhotoAlternate
import androidx.compose.material.icons.rounded.AttachFile
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.CreateNewFolder
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.EnhancedEncryption
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.FolderZip
import androidx.compose.material.icons.rounded.Key
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.LockOpen
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.Star
import androidx.compose.material.icons.rounded.StarBorder
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material.icons.rounded.Warning
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.ImageLoader
import coil.compose.AsyncImage
import coil.request.ImageRequest
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.data.ApiVaultItem
import dev.gpb.app.data.VaultStatusResponse
import dev.gpb.app.ui.components.ConfirmDialog
import dev.gpb.app.ui.components.TextPromptDialog
import dev.gpb.app.ui.components.formatBytes
import dev.gpb.app.ui.components.formatCountdown

@OptIn(ExperimentalMaterial3Api::class, ExperimentalFoundationApi::class)
@Composable
fun VaultScreen(
    status: VaultStatusResponse?,
    loading: Boolean,
    authLoading: Boolean,
    error: String?,
    remainingSeconds: Int,
    items: List<ApiVaultItem>,
    albums: List<ApiVaultAlbum>,
    kindFilter: String,
    favouritesOnly: Boolean,
    query: String,
    selectedAlbumId: String?,
    warnings: List<String>,
    recoveryKeyToShow: String?,
    gridState: LazyGridState,
    vaultImageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onRefresh: () -> Unit,
    onInitVault: (passphrase: String, confirm: String) -> Unit,
    onAcknowledgeRecoveryKey: () -> Unit,
    onUnlockVault: (passphrase: String) -> Unit,
    onRecoverVault: (recoveryKey: String, passphrase: String, confirm: String, onDone: () -> Unit) -> Unit,
    onLockVault: () -> Unit,
    onKindFilterChange: (String) -> Unit,
    onToggleFavouritesOnly: (Boolean) -> Unit,
    onToggleItemFavourite: (ApiVaultItem) -> Unit,
    onQueryChange: (String) -> Unit,
    onSelectAlbum: (String?) -> Unit,
    onCreateAlbum: (String) -> Unit,
    onRenameAlbum: (String, String) -> Unit,
    onDeleteAlbum: (String) -> Unit,
    onAddItemsToAlbum: (albumId: String, itemIds: List<String>) -> Unit,
    onDownloadItems: (List<ApiVaultItem>, albumName: String?) -> Unit,
    onDownloadAlbumAll: (ApiVaultAlbum) -> Unit,
    onDownloadAlbumZip: (ApiVaultAlbum) -> Unit,
    onDeleteItems: (itemIds: List<String>, unexclude: Boolean) -> Unit,
    onSealUris: (uris: List<Uri>, albumId: String?, notes: String?, tags: String?) -> Unit,
    onUploadUris: (uris: List<Uri>, albumId: String?, notes: String?, tags: String?) -> Unit,
    onBeforeSystemPicker: () -> Unit = {},
    onAfterSystemPicker: () -> Unit = {},
    onOpenItem: (index: Int) -> Unit
) {
    when {
        !recoveryKeyToShow.isNullOrBlank() -> {
            RecoveryKeyScreen(
                recoveryKey = recoveryKeyToShow,
                onAcknowledge = onAcknowledgeRecoveryKey
            )
        }
        status == null && loading -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator()
            }
        }
        status?.headerMissing == true -> {
            VaultHeaderMissingScreen(onRefresh = onRefresh)
        }
        status?.initialized == false -> {
            VaultInitScreen(
                status = status,
                loading = authLoading,
                error = error,
                onInit = onInitVault
            )
        }
        status?.unlocked != true -> {
            VaultLockedScreen(
                status = status,
                loading = authLoading,
                error = error,
                onUnlock = onUnlockVault,
                onRecover = onRecoverVault,
                onSealUris = onSealUris,
                onBeforeSystemPicker = onBeforeSystemPicker,
                onAfterSystemPicker = onAfterSystemPicker
            )
        }
        else -> {
            VaultUnlockedContent(
                status = status,
                loading = loading,
                remainingSeconds = remainingSeconds,
                items = items,
                albums = albums,
                kindFilter = kindFilter,
                favouritesOnly = favouritesOnly,
                query = query,
                selectedAlbumId = selectedAlbumId,
                warnings = warnings,
                gridState = gridState,
                vaultImageLoader = vaultImageLoader,
                resolveUrl = resolveUrl,
                onRefresh = onRefresh,
                onLock = onLockVault,
                onKindFilterChange = onKindFilterChange,
                onToggleFavouritesOnly = onToggleFavouritesOnly,
                onToggleItemFavourite = onToggleItemFavourite,
                onQueryChange = onQueryChange,
                onSelectAlbum = onSelectAlbum,
                onCreateAlbum = onCreateAlbum,
                onRenameAlbum = onRenameAlbum,
                onDeleteAlbum = onDeleteAlbum,
                onAddItemsToAlbum = onAddItemsToAlbum,
                onDownloadItems = onDownloadItems,
                onDownloadAlbumAll = onDownloadAlbumAll,
                onDownloadAlbumZip = onDownloadAlbumZip,
                onDeleteItems = onDeleteItems,
                onUploadUris = onUploadUris,
                onBeforeSystemPicker = onBeforeSystemPicker,
                onAfterSystemPicker = onAfterSystemPicker,
                onOpenItem = onOpenItem
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun VaultHeaderMissingScreen(onRefresh: () -> Unit) {
    Scaffold(topBar = { TopAppBar(title = { Text("Vault", fontWeight = FontWeight.SemiBold) }) }) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(20.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp)
        ) {
            Surface(
                color = MaterialTheme.colorScheme.errorContainer,
                shape = RoundedCornerShape(20.dp),
                modifier = Modifier.fillMaxWidth()
            ) {
                Column(
                    modifier = Modifier.padding(20.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp)
                    ) {
                        Icon(
                            Icons.Rounded.Warning,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.error,
                            modifier = Modifier.size(32.dp)
                        )
                        Text(
                            text = "Vault header missing",
                            style = MaterialTheme.typography.titleLarge,
                            color = MaterialTheme.colorScheme.onErrorContainer
                        )
                    }
                    Text(
                        text = "The vault header file (vault.json) is missing on the server while encrypted vault data may still be present on disk. Do not initialize a new vault — restore vault.json from your backup so existing encrypted items remain recoverable.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onErrorContainer
                    )
                    Button(
                        onClick = onRefresh,
                        colors = ButtonDefaults.buttonColors(containerColor = MaterialTheme.colorScheme.error),
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Text("Check again")
                    }
                }
            }
        }
    }
}

@Composable
private fun RecoveryKeyScreen(
    recoveryKey: String,
    onAcknowledge: () -> Unit
) {
    val context = LocalContext.current
    var savedChecked by remember { mutableStateOf(false) }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center
    ) {
        Icon(
            Icons.Rounded.Key,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.primary,
            modifier = Modifier.size(48.dp)
        )
        Spacer(Modifier.height(12.dp))
        Text("Save your recovery key", style = MaterialTheme.typography.headlineMedium)
        Spacer(Modifier.height(8.dp))
        Text(
            text = "This 56-character recovery key is shown only once and is never stored on this device. Save it in a password manager or offline.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant
        )
        Spacer(Modifier.height(20.dp))
        Surface(
            color = MaterialTheme.colorScheme.surfaceVariant,
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier.fillMaxWidth()
        ) {
            Text(
                text = recoveryKey,
                style = MaterialTheme.typography.titleMedium.copy(fontFamily = FontFamily.Monospace),
                modifier = Modifier.padding(18.dp)
            )
        }
        Spacer(Modifier.height(14.dp))
        OutlinedButton(
            onClick = {
                val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                val clip = ClipData.newPlainText("gpb vault recovery key", recoveryKey)
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    clip.description.extras = PersistableBundle().apply {
                        putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true)
                    }
                }
                cm.setPrimaryClip(clip)
            },
            shape = RoundedCornerShape(12.dp),
            modifier = Modifier.fillMaxWidth()
        ) {
            Icon(Icons.Rounded.ContentCopy, contentDescription = null)
            Spacer(Modifier.width(8.dp))
            Text("Copy recovery key")
        }
        Spacer(Modifier.height(14.dp))
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clickable { savedChecked = !savedChecked },
            verticalAlignment = Alignment.CenterVertically
        ) {
            Checkbox(checked = savedChecked, onCheckedChange = { savedChecked = it })
            Text(
                text = "I have saved this recovery key somewhere safe.",
                style = MaterialTheme.typography.bodyMedium
            )
        }
        Spacer(Modifier.height(14.dp))
        Button(
            onClick = onAcknowledge,
            enabled = savedChecked,
            shape = RoundedCornerShape(14.dp),
            modifier = Modifier
                .fillMaxWidth()
                .height(50.dp)
        ) {
            Text("Open Vault")
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun VaultInitScreen(
    status: VaultStatusResponse,
    loading: Boolean,
    error: String?,
    onInit: (String, String) -> Unit
) {
    var passphrase by remember { mutableStateOf("") }
    var confirm by remember { mutableStateOf("") }
    var showPass by rememberSaveable { mutableStateOf(false) }

    Scaffold(topBar = { TopAppBar(title = { Text("Vault", fontWeight = FontWeight.SemiBold) }) }) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(20.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp)
        ) {
            ElevatedCard(shape = RoundedCornerShape(24.dp), modifier = Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(22.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    Icon(
                        Icons.Rounded.EnhancedEncryption,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(40.dp)
                    )
                    Text("Set up Post-Quantum Vault", style = MaterialTheme.typography.titleLarge)
                    Text(
                        text = "Protects private photos, videos, and documents with HPKE (MLKEM1024-P384), Argon2id, and AEAD encryption. Choose a passphrase different from your web login password (minimum 12 characters).",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                    if (!status.transportAllowed) {
                        TransportWarningBanner()
                    }
                    OutlinedTextField(
                        value = passphrase,
                        onValueChange = { passphrase = it },
                        label = { Text("Vault passphrase (12+ chars)") },
                        singleLine = true,
                        visualTransformation = if (showPass) VisualTransformation.None else PasswordVisualTransformation(),
                        trailingIcon = {
                            IconButton(onClick = { showPass = !showPass }) {
                                Icon(
                                    if (showPass) Icons.Rounded.VisibilityOff else Icons.Rounded.Visibility,
                                    contentDescription = "Toggle visibility"
                                )
                            }
                        },
                        modifier = Modifier.fillMaxWidth()
                    )
                    OutlinedTextField(
                        value = confirm,
                        onValueChange = { confirm = it },
                        label = { Text("Confirm passphrase") },
                        singleLine = true,
                        visualTransformation = if (showPass) VisualTransformation.None else PasswordVisualTransformation(),
                        modifier = Modifier.fillMaxWidth()
                    )
                    if (!error.isNullOrBlank()) {
                        Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                    }
                    Button(
                        onClick = { onInit(passphrase, confirm) },
                        enabled = !loading && status.transportAllowed && passphrase.length >= 12 && confirm == passphrase,
                        shape = RoundedCornerShape(14.dp),
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(50.dp)
                    ) {
                        if (loading) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = MaterialTheme.colorScheme.onPrimary
                            )
                        } else {
                            Text("Create Vault")
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun VaultLockedScreen(
    status: VaultStatusResponse?,
    loading: Boolean,
    error: String?,
    onUnlock: (String) -> Unit,
    onRecover: (String, String, String, () -> Unit) -> Unit,
    onSealUris: (List<Uri>, String?, String?, String?) -> Unit,
    onBeforeSystemPicker: () -> Unit,
    onAfterSystemPicker: () -> Unit
) {
    var passphrase by remember { mutableStateOf("") }
    var showPass by remember { mutableStateOf(false) }
    var showRecoverSheet by remember { mutableStateOf(false) }
    var sealNotes by remember { mutableStateOf("") }
    var sealTags by remember { mutableStateOf("") }

    val mediaPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.PickMultipleVisualMedia(maxItems = 50)
    ) { uris ->
        onAfterSystemPicker()
        if (uris.isNotEmpty()) {
            onSealUris(uris, null, sealNotes.ifBlank { null }, sealTags.ifBlank { null })
            sealNotes = ""
            sealTags = ""
        }
    }
    val docPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenMultipleDocuments()
    ) { uris ->
        onAfterSystemPicker()
        if (uris.isNotEmpty()) {
            onSealUris(uris, null, sealNotes.ifBlank { null }, sealTags.ifBlank { null })
            sealNotes = ""
            sealTags = ""
        }
    }

    Scaffold(topBar = { TopAppBar(title = { Text("Vault", fontWeight = FontWeight.SemiBold) }) }) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp)
        ) {
            if (status?.transportAllowed == false) {
                TransportWarningBanner()
            }

            ElevatedCard(shape = RoundedCornerShape(24.dp), modifier = Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(22.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp)
                    ) {
                        Icon(
                            Icons.Rounded.Lock,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.primary,
                            modifier = Modifier.size(30.dp)
                        )
                        Column {
                            Text("Vault is locked", style = MaterialTheme.typography.titleLarge)
                            if (status != null) {
                                Text(
                                    text = "${status.blobCount} encrypted items · ${status.inboxCount} waiting in sealed inbox",
                                    style = MaterialTheme.typography.labelMedium,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant
                                )
                            }
                        }
                    }

                    OutlinedTextField(
                        value = passphrase,
                        onValueChange = { passphrase = it },
                        label = { Text("Vault passphrase") },
                        singleLine = true,
                        enabled = !loading,
                        visualTransformation = if (showPass) VisualTransformation.None else PasswordVisualTransformation(),
                        trailingIcon = {
                            IconButton(onClick = { showPass = !showPass }) {
                                Icon(
                                    if (showPass) Icons.Rounded.VisibilityOff else Icons.Rounded.Visibility,
                                    contentDescription = "Toggle visibility"
                                )
                            }
                        },
                        modifier = Modifier.fillMaxWidth()
                    )

                    if (!error.isNullOrBlank()) {
                        Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                    }

                    Button(
                        onClick = {
                            val p = passphrase
                            passphrase = ""
                            onUnlock(p)
                        },
                        enabled = !loading && passphrase.isNotBlank() && status?.transportAllowed != false,
                        shape = RoundedCornerShape(14.dp),
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(50.dp)
                    ) {
                        if (loading) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = MaterialTheme.colorScheme.onPrimary
                            )
                        } else {
                            Icon(Icons.Rounded.LockOpen, contentDescription = null, modifier = Modifier.size(18.dp))
                            Spacer(Modifier.width(8.dp))
                            Text("Unlock Vault")
                        }
                    }

                    TextButton(
                        onClick = { showRecoverSheet = true },
                        modifier = Modifier.align(Alignment.End)
                    ) {
                        Text("Reset with recovery key")
                    }
                }
            }

            ElevatedCard(shape = RoundedCornerShape(24.dp), modifier = Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(20.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        Icon(Icons.Rounded.Shield, contentDescription = null, tint = MaterialTheme.colorScheme.tertiary)
                        Text("Seal photos/files while locked", style = MaterialTheme.typography.titleMedium)
                    }
                    Text(
                        text = "Files are stream-encrypted directly into the vault using its public key — no passphrase needed.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                    OutlinedTextField(
                        value = sealNotes,
                        onValueChange = { sealNotes = it },
                        label = { Text("Notes (optional)") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                    OutlinedTextField(
                        value = sealTags,
                        onValueChange = { sealTags = it },
                        label = { Text("Tags, comma-separated (optional)") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                        Button(
                            onClick = {
                                onBeforeSystemPicker()
                                try {
                                    mediaPicker.launch(
                                        PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageAndVideo)
                                    )
                                } catch (e: Exception) {
                                    onAfterSystemPicker()
                                    throw e
                                }
                            },
                            enabled = status?.transportAllowed != false,
                            shape = RoundedCornerShape(12.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Icon(Icons.Rounded.AddPhotoAlternate, contentDescription = null, modifier = Modifier.size(18.dp))
                            Spacer(Modifier.width(6.dp))
                            Text("Photos/Videos")
                        }
                        OutlinedButton(
                            onClick = {
                                onBeforeSystemPicker()
                                try {
                                    docPicker.launch(arrayOf("*/*"))
                                } catch (e: Exception) {
                                    onAfterSystemPicker()
                                    throw e
                                }
                            },
                            enabled = status?.transportAllowed != false,
                            shape = RoundedCornerShape(12.dp),
                            modifier = Modifier.weight(1f)
                        ) {
                            Icon(Icons.Rounded.AttachFile, contentDescription = null, modifier = Modifier.size(18.dp))
                            Spacer(Modifier.width(6.dp))
                            Text("Any file")
                        }
                    }
                }
            }
        }
    }

    if (showRecoverSheet) {
        ModalBottomSheet(onDismissRequest = { showRecoverSheet = false }) {
            var recoveryKey by remember { mutableStateOf("") }
            var newPass by remember { mutableStateOf("") }
            var confirmPass by remember { mutableStateOf("") }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 24.dp, vertical = 12.dp)
                    .padding(bottom = 24.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp)
            ) {
                Text("Reset vault passphrase", style = MaterialTheme.typography.titleLarge)
                OutlinedTextField(
                    value = recoveryKey,
                    onValueChange = { recoveryKey = it },
                    label = { Text("56-character recovery key") },
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = newPass,
                    onValueChange = { newPass = it },
                    label = { Text("New passphrase (12+ chars)") },
                    visualTransformation = PasswordVisualTransformation(),
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = confirmPass,
                    onValueChange = { confirmPass = it },
                    label = { Text("Confirm new passphrase") },
                    visualTransformation = PasswordVisualTransformation(),
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                if (!error.isNullOrBlank()) {
                    Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                }
                Button(
                    onClick = {
                        onRecover(recoveryKey, newPass, confirmPass) {
                            showRecoverSheet = false
                        }
                    },
                    enabled = !loading && recoveryKey.isNotBlank() && newPass.length >= 12 && newPass == confirmPass,
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Text("Reset & unlock")
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalFoundationApi::class)
@Composable
private fun VaultUnlockedContent(
    status: VaultStatusResponse,
    loading: Boolean,
    remainingSeconds: Int,
    items: List<ApiVaultItem>,
    albums: List<ApiVaultAlbum>,
    kindFilter: String,
    favouritesOnly: Boolean,
    query: String,
    selectedAlbumId: String?,
    warnings: List<String>,
    gridState: LazyGridState,
    vaultImageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onRefresh: () -> Unit,
    onLock: () -> Unit,
    onKindFilterChange: (String) -> Unit,
    onToggleFavouritesOnly: (Boolean) -> Unit,
    onToggleItemFavourite: (ApiVaultItem) -> Unit,
    onQueryChange: (String) -> Unit,
    onSelectAlbum: (String?) -> Unit,
    onCreateAlbum: (String) -> Unit,
    onRenameAlbum: (String, String) -> Unit,
    onDeleteAlbum: (String) -> Unit,
    onAddItemsToAlbum: (String, List<String>) -> Unit,
    onDownloadItems: (List<ApiVaultItem>, String?) -> Unit,
    onDownloadAlbumAll: (ApiVaultAlbum) -> Unit,
    onDownloadAlbumZip: (ApiVaultAlbum) -> Unit,
    onDeleteItems: (List<String>, Boolean) -> Unit,
    onUploadUris: (List<Uri>, String?, String?, String?) -> Unit,
    onBeforeSystemPicker: () -> Unit,
    onAfterSystemPicker: () -> Unit,
    onOpenItem: (Int) -> Unit
) {
    var selectedIds by remember(selectedAlbumId, kindFilter, favouritesOnly, query) {
        mutableStateOf<Set<String>>(emptySet())
    }
    val selectionMode = selectedIds.isNotEmpty()
    var showCreateAlbum by remember { mutableStateOf(false) }
    var albumToRename by remember { mutableStateOf<ApiVaultAlbum?>(null) }
    var albumToDelete by remember { mutableStateOf<ApiVaultAlbum?>(null) }
    var albumToDownload by remember { mutableStateOf<ApiVaultAlbum?>(null) }
    var showUploadSheet by remember { mutableStateOf(false) }
    var showAddToAlbumDialog by remember { mutableStateOf(false) }
    var showDeleteConfirm by remember { mutableStateOf(false) }
    var showDownloadPlaintextWarning by remember { mutableStateOf<List<ApiVaultItem>?>(null) }

    val activeAlbum = albums.firstOrNull { it.id == selectedAlbumId }
    var albumMenuOpen by remember(activeAlbum?.id) { mutableStateOf(false) }

    BackHandler(enabled = selectionMode) { selectedIds = emptySet() }
    BackHandler(enabled = !selectionMode && activeAlbum != null) { onSelectAlbum(null) }

    Scaffold(
        topBar = {
            if (selectionMode) {
                TopAppBar(
                    navigationIcon = {
                        IconButton(onClick = { selectedIds = emptySet() }) {
                            Icon(Icons.Rounded.Close, contentDescription = "Clear selection")
                        }
                    },
                    title = { Text("${selectedIds.size} selected") },
                    actions = {
                        IconButton(onClick = { showAddToAlbumDialog = true }) {
                            Icon(Icons.Rounded.CreateNewFolder, contentDescription = "Add to vault album")
                        }
                        IconButton(onClick = {
                            showDownloadPlaintextWarning = items.filter { it.id in selectedIds }
                        }) {
                            Icon(Icons.Rounded.Download, contentDescription = "Download to phone")
                        }
                        IconButton(onClick = { showDeleteConfirm = true }) {
                            Icon(
                                Icons.Rounded.Delete,
                                contentDescription = "Delete from vault",
                                tint = MaterialTheme.colorScheme.error
                            )
                        }
                    }
                )
            } else if (activeAlbum != null) {
                TopAppBar(
                    navigationIcon = {
                        IconButton(onClick = { onSelectAlbum(null) }) {
                            Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back to vault")
                        }
                    },
                    title = {
                        Text(
                            text = activeAlbum.name,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis
                        )
                    },
                    actions = {
                        Surface(
                            color = MaterialTheme.colorScheme.primaryContainer,
                            shape = RoundedCornerShape(10.dp),
                            modifier = Modifier.padding(end = 4.dp)
                        ) {
                            Text(
                                text = formatCountdown(remainingSeconds),
                                style = MaterialTheme.typography.labelMedium.copy(fontFamily = FontFamily.Monospace),
                                color = MaterialTheme.colorScheme.onPrimaryContainer,
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp)
                            )
                        }
                        IconButton(onClick = onLock) {
                            Icon(Icons.Rounded.Lock, contentDescription = "Lock vault")
                        }
                        Box {
                            IconButton(onClick = { albumMenuOpen = true }) {
                                Icon(Icons.Rounded.MoreVert, contentDescription = "Album options")
                            }
                            DropdownMenu(expanded = albumMenuOpen, onDismissRequest = { albumMenuOpen = false }) {
                                DropdownMenuItem(
                                    text = { Text("Rename album") },
                                    leadingIcon = { Icon(Icons.Rounded.Edit, contentDescription = null) },
                                    onClick = {
                                        albumMenuOpen = false
                                        albumToRename = activeAlbum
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
                                        albumMenuOpen = false
                                        albumToDelete = activeAlbum
                                    }
                                )
                            }
                        }
                    }
                )
            } else {
                TopAppBar(
                    title = { Text("Vault", fontWeight = FontWeight.SemiBold) },
                    actions = {
                        Surface(
                            color = MaterialTheme.colorScheme.primaryContainer,
                            shape = RoundedCornerShape(10.dp),
                            modifier = Modifier.padding(end = 6.dp)
                        ) {
                            Text(
                                text = formatCountdown(remainingSeconds),
                                style = MaterialTheme.typography.labelMedium.copy(fontFamily = FontFamily.Monospace),
                                color = MaterialTheme.colorScheme.onPrimaryContainer,
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp)
                            )
                        }
                        TextButton(onClick = onLock) {
                            Icon(Icons.Rounded.Lock, contentDescription = null, modifier = Modifier.size(16.dp))
                            Spacer(Modifier.width(4.dp))
                            Text("Lock")
                        }
                    }
                )
            }
        },
        floatingActionButton = {
            ExtendedFloatingActionButton(
                onClick = { showUploadSheet = true },
                icon = { Icon(Icons.Rounded.Add, contentDescription = "Upload to Vault") },
                text = { Text("Upload to Vault") }
            )
        }
    ) { padding ->
        LazyVerticalGrid(
            state = gridState,
            columns = GridCells.Fixed(3),
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
            horizontalArrangement = Arrangement.spacedBy(2.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
            contentPadding = PaddingValues(bottom = 96.dp)
        ) {
            item(span = { GridItemSpan(maxLineSpan) }) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 12.dp, vertical = 6.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp)
                ) {
                    if (warnings.isNotEmpty()) {
                        Surface(
                            color = MaterialTheme.colorScheme.errorContainer,
                            shape = RoundedCornerShape(12.dp),
                            modifier = Modifier.fillMaxWidth()
                        ) {
                            Text(
                                text = warnings.joinToString("\n"),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onErrorContainer,
                                modifier = Modifier.padding(10.dp)
                            )
                        }
                    }

                    if (activeAlbum == null) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            Text(
                                text = "${items.size} item${if (items.size == 1) "" else "s"} · Decrypted thumbnails in RAM only",
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant
                            )
                            TextButton(onClick = { showCreateAlbum = true }) {
                                Icon(Icons.Rounded.CreateNewFolder, contentDescription = null, modifier = Modifier.size(16.dp))
                                Spacer(Modifier.width(4.dp))
                                Text("New Album")
                            }
                        }

                        if (albums.isNotEmpty()) {
                            LazyRow(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                                items(albums, key = { it.id }) { album ->
                                    VaultAlbumChipCard(
                                        album = album,
                                        vaultImageLoader = vaultImageLoader,
                                        resolveUrl = resolveUrl,
                                        onClick = { onSelectAlbum(album.id) },
                                        onRename = { albumToRename = album },
                                        onDelete = { albumToDelete = album },
                                        onDownload = { albumToDownload = album }
                                    )
                                }
                            }
                        }
                    } else {
                        Text(
                            text = "${items.size} item${if (items.size == 1) "" else "s"} · Decrypted thumbnails in RAM only",
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )

                        if (activeAlbum.itemCount > 0 || items.isNotEmpty()) {
                            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                                Button(
                                    onClick = { albumToDownload = activeAlbum },
                                    shape = RoundedCornerShape(10.dp),
                                    modifier = Modifier.weight(1f)
                                ) {
                                    Icon(Icons.Rounded.Download, contentDescription = null, modifier = Modifier.size(16.dp))
                                    Spacer(Modifier.width(6.dp))
                                    Text("Save album")
                                }
                                OutlinedButton(
                                    onClick = { onDownloadAlbumZip(activeAlbum) },
                                    shape = RoundedCornerShape(10.dp)
                                ) {
                                    Icon(Icons.Rounded.FolderZip, contentDescription = null, modifier = Modifier.size(16.dp))
                                    Spacer(Modifier.width(4.dp))
                                    Text(".zip")
                                }
                            }
                        }
                    }

                    OutlinedTextField(
                        value = query,
                        onValueChange = onQueryChange,
                        placeholder = { Text("Search vault filename, notes, or tags") },
                        leadingIcon = { Icon(Icons.Rounded.Search, contentDescription = null) },
                        trailingIcon = {
                            if (query.isNotEmpty()) {
                                IconButton(onClick = { onQueryChange("") }) {
                                    Icon(Icons.Rounded.Close, contentDescription = "Clear search")
                                }
                            }
                        },
                        singleLine = true,
                        shape = RoundedCornerShape(14.dp),
                        modifier = Modifier.fillMaxWidth()
                    )

                    Row(
                        modifier = Modifier.horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        listOf(
                            "all" to "All",
                            "photo" to "Photos",
                            "video" to "Videos",
                            "file" to "Files"
                        ).forEach { (key, label) ->
                            FilterChip(
                                selected = kindFilter == key,
                                onClick = { onKindFilterChange(key) },
                                label = { Text(label) }
                            )
                        }
                        FilterChip(
                            selected = favouritesOnly,
                            onClick = { onToggleFavouritesOnly(!favouritesOnly) },
                            label = { Text("★ Favourites") }
                        )
                    }
                }
            }

            if (loading && items.isEmpty()) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    Box(modifier = Modifier.fillMaxWidth().padding(32.dp), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                }
            } else if (items.isEmpty()) {
                item(span = { GridItemSpan(maxLineSpan) }) {
                    Box(modifier = Modifier.fillMaxWidth().padding(32.dp), contentAlignment = Alignment.Center) {
                        Text(
                            text = when {
                                favouritesOnly -> "No favourite items match this view."
                                activeAlbum != null && query.isBlank() && kindFilter == "all" ->
                                    "This vault album is empty. Tap Upload to Vault to add items."
                                else -> "No encrypted items match this view."
                            },
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                }
            } else {
                itemsIndexed(items, key = { _, item -> item.id }) { index, item ->
                    val isSelected = item.id in selectedIds
                    VaultGridCell(
                        item = item,
                        thumbUrl = item.thumbUrl?.let(resolveUrl),
                        imageLoader = vaultImageLoader,
                        selected = isSelected,
                        selectionMode = selectionMode,
                        onClick = {
                            if (selectionMode) {
                                selectedIds = if (isSelected) selectedIds - item.id else selectedIds + item.id
                            } else {
                                onOpenItem(index)
                            }
                        },
                        onLongClick = {
                            selectedIds = selectedIds + item.id
                        },
                        onToggleFavourite = { onToggleItemFavourite(item) }
                    )
                }
            }
        }
    }

    if (showCreateAlbum) {
        TextPromptDialog(
            title = "New vault album",
            label = "Album name",
            confirmText = "Create",
            supportingText = "Album metadata is stored encrypted inside the vault.",
            onConfirm = { name ->
                onCreateAlbum(name)
                showCreateAlbum = false
            },
            onDismiss = { showCreateAlbum = false }
        )
    }

    albumToRename?.let { album ->
        TextPromptDialog(
            title = "Rename vault album",
            label = "Album name",
            initialValue = album.name,
            confirmText = "Rename",
            onConfirm = { name ->
                onRenameAlbum(album.id, name)
                albumToRename = null
            },
            onDismiss = { albumToRename = null }
        )
    }

    albumToDelete?.let { album ->
        ConfirmDialog(
            title = "Delete vault album?",
            message = "\"${album.name}\" will be removed. The encrypted items remain safely inside the vault.",
            confirmText = "Delete",
            destructive = true,
            onConfirm = {
                onDeleteAlbum(album.id)
                albumToDelete = null
            },
            onDismiss = { albumToDelete = null }
        )
    }

    albumToDownload?.let { album ->
        ConfirmDialog(
            title = "Download decrypted album?",
            message = "This will save decrypted plaintext copies of all items in \"${album.name}\" into Pictures/gpb-vault/${album.name} (or Downloads/gpb-vault) on your phone.",
            confirmText = "Download plaintext",
            destructive = false,
            onConfirm = {
                onDownloadAlbumAll(album)
                albumToDownload = null
            },
            onDismiss = { albumToDownload = null }
        )
    }

    showDownloadPlaintextWarning?.let { list ->
        ConfirmDialog(
            title = "Save plaintext copy?",
            message = "Decrypted copies of ${list.size} item${if (list.size == 1) "" else "s"} will be stored unencrypted in gpb-vault on your device.",
            confirmText = "Download",
            onConfirm = {
                onDownloadItems(list, activeAlbum?.name)
                showDownloadPlaintextWarning = null
                selectedIds = emptySet()
            },
            onDismiss = { showDownloadPlaintextWarning = null }
        )
    }

    if (showDeleteConfirm) {
        var unexclude by remember { mutableStateOf(false) }
        AlertDialog(
            onDismissRequest = { showDeleteConfirm = false },
            title = { Text("Delete ${selectedIds.size} vault item${if (selectedIds.size == 1) "" else "s"}?") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    Text("This permanently erases the encrypted blobs from the vault.")
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween
                    ) {
                        Text(
                            "Allow Google Photos re-sync",
                            style = MaterialTheme.typography.bodyMedium,
                            modifier = Modifier.weight(1f)
                        )
                        Switch(checked = unexclude, onCheckedChange = { unexclude = it })
                    }
                }
            },
            confirmButton = {
                Button(
                    colors = ButtonDefaults.buttonColors(containerColor = MaterialTheme.colorScheme.error),
                    onClick = {
                        onDeleteItems(selectedIds.toList(), unexclude)
                        selectedIds = emptySet()
                        showDeleteConfirm = false
                    }
                ) { Text("Delete permanently") }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteConfirm = false }) { Text("Cancel") }
            }
        )
    }

    if (showAddToAlbumDialog) {
        AlertDialog(
            onDismissRequest = { showAddToAlbumDialog = false },
            title = { Text("Add to vault album") },
            text = {
                if (albums.isEmpty()) {
                    Text("Create a vault album first.")
                } else {
                    LazyColumn(modifier = Modifier.height((albums.size * 50).coerceAtMost(220).dp)) {
                        items(albums, key = { it.id }) { va ->
                            Surface(
                                onClick = {
                                    onAddItemsToAlbum(va.id, selectedIds.toList())
                                    selectedIds = emptySet()
                                    showAddToAlbumDialog = false
                                },
                                shape = RoundedCornerShape(10.dp),
                                modifier = Modifier.fillMaxWidth()
                            ) {
                                Row(
                                    modifier = Modifier.padding(12.dp),
                                    horizontalArrangement = Arrangement.SpaceBetween
                                ) {
                                    Text(va.name, style = MaterialTheme.typography.bodyLarge)
                                    Text("${va.itemCount}", style = MaterialTheme.typography.labelMedium)
                                }
                            }
                        }
                    }
                }
            },
            confirmButton = {},
            dismissButton = {
                TextButton(onClick = { showAddToAlbumDialog = false }) { Text("Close") }
            }
        )
    }

    if (showUploadSheet) {
        VaultUploadSheet(
            albums = albums,
            defaultAlbumId = selectedAlbumId,
            onUpload = { uris, albumId, notes, tags ->
                onUploadUris(uris, albumId, notes, tags)
                showUploadSheet = false
            },
            onBeforeSystemPicker = onBeforeSystemPicker,
            onAfterSystemPicker = onAfterSystemPicker,
            onDismiss = { showUploadSheet = false }
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun VaultUploadSheet(
    albums: List<ApiVaultAlbum>,
    defaultAlbumId: String?,
    onUpload: (List<Uri>, String?, String?, String?) -> Unit,
    onBeforeSystemPicker: () -> Unit,
    onAfterSystemPicker: () -> Unit,
    onDismiss: () -> Unit
) {
    var selectedAlbumId by remember { mutableStateOf(defaultAlbumId) }
    var notes by remember { mutableStateOf("") }
    var tags by remember { mutableStateOf("") }

    val mediaPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.PickMultipleVisualMedia(maxItems = 50)
    ) { uris ->
        onAfterSystemPicker()
        if (uris.isNotEmpty()) {
            onUpload(uris, selectedAlbumId, notes.ifBlank { null }, tags.ifBlank { null })
        }
    }
    val docPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenMultipleDocuments()
    ) { uris ->
        onAfterSystemPicker()
        if (uris.isNotEmpty()) {
            onUpload(uris, selectedAlbumId, notes.ifBlank { null }, tags.ifBlank { null })
        }
    }

    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 24.dp, vertical = 12.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            Text("Upload to Vault", style = MaterialTheme.typography.titleLarge)
            if (albums.isNotEmpty()) {
                Text("Vault album", style = MaterialTheme.typography.labelMedium)
                Row(
                    modifier = Modifier.horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    FilterChip(
                        selected = selectedAlbumId == null,
                        onClick = { selectedAlbumId = null },
                        label = { Text("None") }
                    )
                    albums.forEach { va ->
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
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp), modifier = Modifier.fillMaxWidth()) {
                Button(
                    onClick = {
                        onBeforeSystemPicker()
                        try {
                            mediaPicker.launch(
                                PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageAndVideo)
                            )
                        } catch (e: Exception) {
                            onAfterSystemPicker()
                            throw e
                        }
                    },
                    modifier = Modifier.weight(1f)
                ) {
                    Icon(Icons.Rounded.AddPhotoAlternate, contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.width(6.dp))
                    Text("Photos/Videos")
                }
                OutlinedButton(
                    onClick = {
                        onBeforeSystemPicker()
                        try {
                            docPicker.launch(arrayOf("*/*"))
                        } catch (e: Exception) {
                            onAfterSystemPicker()
                            throw e
                        }
                    },
                    modifier = Modifier.weight(1f)
                ) {
                    Icon(Icons.Rounded.AttachFile, contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.width(6.dp))
                    Text("Documents")
                }
            }
        }
    }
}

@Composable
private fun VaultAlbumChipCard(
    album: ApiVaultAlbum,
    vaultImageLoader: ImageLoader,
    resolveUrl: (String) -> String,
    onClick: () -> Unit,
    onRename: () -> Unit,
    onDelete: () -> Unit,
    onDownload: () -> Unit
) {
    val context = LocalContext.current
    var menuOpen by remember { mutableStateOf(false) }

    ElevatedCard(
        shape = RoundedCornerShape(14.dp),
        modifier = Modifier
            .width(148.dp)
            .clickable(onClick = onClick)
    ) {
        Row(
            modifier = Modifier
                .background(MaterialTheme.colorScheme.surface)
                .padding(8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            Box(
                modifier = Modifier
                    .size(40.dp)
                    .clip(RoundedCornerShape(10.dp))
                    .background(MaterialTheme.colorScheme.surfaceVariant),
                contentAlignment = Alignment.Center
            ) {
                if (!album.coverUrl.isNullOrBlank()) {
                    AsyncImage(
                        model = ImageRequest.Builder(context)
                            .data(resolveUrl(album.coverUrl))
                            .crossfade(false)
                            .build(),
                        imageLoader = vaultImageLoader,
                        contentDescription = album.name,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize()
                    )
                } else {
                    Icon(Icons.Rounded.Folder, contentDescription = null, modifier = Modifier.size(20.dp))
                }
            }
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = album.name,
                    style = MaterialTheme.typography.labelLarge,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
                Text(
                    text = "${album.itemCount}",
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant
                )
            }
            Box {
                IconButton(onClick = { menuOpen = true }, modifier = Modifier.size(24.dp)) {
                    Icon(Icons.Rounded.MoreVert, contentDescription = "Album menu", modifier = Modifier.size(16.dp))
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    DropdownMenuItem(
                        text = { Text("Download") },
                        leadingIcon = { Icon(Icons.Rounded.Download, contentDescription = null) },
                        onClick = { menuOpen = false; onDownload() }
                    )
                    DropdownMenuItem(
                        text = { Text("Rename") },
                        leadingIcon = { Icon(Icons.Rounded.Edit, contentDescription = null) },
                        onClick = { menuOpen = false; onRename() }
                    )
                    DropdownMenuItem(
                        text = { Text("Delete", color = MaterialTheme.colorScheme.error) },
                        leadingIcon = {
                            Icon(Icons.Rounded.Delete, contentDescription = null, tint = MaterialTheme.colorScheme.error)
                        },
                        onClick = { menuOpen = false; onDelete() }
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun VaultGridCell(
    item: ApiVaultItem,
    thumbUrl: String?,
    imageLoader: ImageLoader,
    selected: Boolean,
    selectionMode: Boolean,
    onClick: () -> Unit,
    onLongClick: () -> Unit,
    onToggleFavourite: () -> Unit
) {
    val context = LocalContext.current
    Box(
        modifier = Modifier
            .aspectRatio(1f)
            .background(MaterialTheme.colorScheme.surfaceVariant)
            .combinedClickable(onClick = onClick, onLongClick = onLongClick),
        contentAlignment = Alignment.Center
    ) {
        if (thumbUrl != null) {
            AsyncImage(
                model = ImageRequest.Builder(context)
                    .data(thumbUrl)
                    .crossfade(false)
                    .build(),
                imageLoader = imageLoader,
                contentDescription = item.filename,
                contentScale = ContentScale.Crop,
                modifier = Modifier
                    .fillMaxSize()
                    .padding(if (selected) 4.dp else 0.dp)
            )
        } else {
            Column(
                horizontalAlignment = Alignment.CenterHorizontally,
                modifier = Modifier.padding(8.dp)
            ) {
                Icon(
                    imageVector = if (item.kind == "video") Icons.Rounded.PlayArrow else Icons.Rounded.Description,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(32.dp)
                )
                Text(
                    text = item.filename,
                    style = MaterialTheme.typography.labelSmall,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    color = MaterialTheme.colorScheme.onSurfaceVariant
                )
                Text(
                    text = formatBytes(item.size),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant
                )
            }
        }

        if (item.kind == "video") {
            Surface(
                color = Color.Black.copy(alpha = 0.6f),
                shape = RoundedCornerShape(6.dp),
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .padding(5.dp)
            ) {
                Icon(
                    Icons.Rounded.PlayArrow,
                    contentDescription = "Video",
                    tint = Color.White,
                    modifier = Modifier
                        .padding(2.dp)
                        .size(16.dp)
                )
            }
        }

        IconButton(
            onClick = onToggleFavourite,
            modifier = Modifier
                .align(Alignment.TopEnd)
                .padding(2.dp)
                .size(32.dp)
        ) {
            Icon(
                imageVector = if (item.favourite) Icons.Rounded.Star else Icons.Rounded.StarBorder,
                contentDescription = if (item.favourite) "Unfavourite" else "Favourite",
                tint = if (item.favourite) Color(0xFFF59E0B) else Color.White,
                modifier = Modifier
                    .size(20.dp)
                    .background(Color.Black.copy(alpha = 0.5f), CircleShape)
                    .padding(2.dp)
            )
        }

        if (selectionMode) {
            Icon(
                Icons.Rounded.CheckCircle,
                contentDescription = null,
                tint = if (selected) MaterialTheme.colorScheme.primary else Color.White.copy(alpha = 0.65f),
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
private fun TransportWarningBanner() {
    Surface(
        color = MaterialTheme.colorScheme.errorContainer,
        shape = RoundedCornerShape(14.dp),
        modifier = Modifier.fillMaxWidth()
    ) {
        Row(
            modifier = Modifier.padding(12.dp),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.Top
        ) {
            Icon(Icons.Rounded.Warning, contentDescription = null, tint = MaterialTheme.colorScheme.error)
            Text(
                text = "Vault access requires HTTPS or direct loopback. Connect to your gpb server over https:// to unlock or seal items.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onErrorContainer
            )
        }
    }
}
