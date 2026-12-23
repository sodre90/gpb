package dev.gpb.app

import android.content.ContentResolver
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.WindowManager
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.FolderCopy
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.gpb.app.data.ApiAlbum
import dev.gpb.app.data.ApiVaultAlbum
import dev.gpb.app.net.GpbApiException
import dev.gpb.app.net.MediaDownloader
import dev.gpb.app.net.TofuTrustManager
import dev.gpb.app.ui.components.formatBytes
import dev.gpb.app.ui.theme.GpbTheme
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * Handles Android ACTION_SEND / ACTION_SEND_MULTIPLE shares from Gallery, WhatsApp, Files, etc.
 * Presents a lightweight Material 3 bottom sheet to either seal directly into the Vault (works
 * even while locked) or upload into a Local Album.
 */
class ShareReceiveActivity : ComponentActivity() {

    private val gpbApp: GpbApp
        get() = application as GpbApp

    private var sharedUrisState by mutableStateOf<List<Uri>>(emptyList())

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        applyFlagSecure()

        val sharedUris = extractUris(intent)
        if (sharedUris.isEmpty()) {
            Toast.makeText(this, "No files found in share intent.", Toast.LENGTH_SHORT).show()
            finish()
            return
        }

        val loggedIn = !gpbApp.secureStore.sessionToken.isNullOrBlank() &&
            !gpbApp.secureStore.serverUrl.isNullOrBlank()
        if (!loggedIn) {
            Toast.makeText(this, "Open gpb and sign in before sharing files.", Toast.LENGTH_LONG).show()
            startActivity(Intent(this, MainActivity::class.java))
            finish()
            return
        }

        sharedUrisState = sharedUris

        setContent {
            GpbTheme {
                ShareReceiveSheet(
                    app = gpbApp,
                    uris = sharedUrisState,
                    onFinish = { finish() }
                )
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        applyFlagSecure()
        val nextUris = extractUris(intent)
        if (nextUris.isEmpty()) {
            Toast.makeText(this, "No files found in share intent.", Toast.LENGTH_SHORT).show()
            return
        }
        val loggedIn = !gpbApp.secureStore.sessionToken.isNullOrBlank() &&
            !gpbApp.secureStore.serverUrl.isNullOrBlank()
        if (!loggedIn) {
            Toast.makeText(this, "Open gpb and sign in before sharing files.", Toast.LENGTH_LONG).show()
            startActivity(Intent(this, MainActivity::class.java))
            finish()
            return
        }
        sharedUrisState = nextUris
    }

    private fun applyFlagSecure() {
        if (gpbApp.secureStore.flagSecureEnabled) {
            window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
    }

    // A file:// address would be opened as this app, whose private files another app could then
    // have it upload; a content:// one is checked by the app that owns it.
    private fun extractUris(intent: Intent?): List<Uri> =
        sharedStreams(intent).filter { it.scheme == ContentResolver.SCHEME_CONTENT }

    private fun sharedStreams(intent: Intent?): List<Uri> {
        if (intent == null) return emptyList()
        return when (intent.action) {
            Intent.ACTION_SEND -> {
                val uri = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableExtra(Intent.EXTRA_STREAM)
                }
                listOfNotNull(uri)
            }
            Intent.ACTION_SEND_MULTIPLE -> {
                val list = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)
                }
                list.orEmpty()
            }
            else -> emptyList()
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ShareReceiveSheet(
    app: GpbApp,
    uris: List<Uri>,
    onFinish: () -> Unit
) {
    val scope = rememberCoroutineScope()
    var localAlbums by remember { mutableStateOf<List<ApiAlbum>>(emptyList()) }
    var vaultAlbums by remember { mutableStateOf<List<ApiVaultAlbum>>(emptyList()) }
    var vaultUnlocked by remember { mutableStateOf(false) }
    var selectedLocalAlbumId by remember { mutableStateOf<String?>(null) }
    var selectedVaultAlbumId by remember { mutableStateOf<String?>(null) }
    var newLocalAlbumName by remember { mutableStateOf("") }
    var notes by remember { mutableStateOf("") }
    var tags by remember { mutableStateOf("") }
    var mode by remember { mutableStateOf("vault") } // "vault" or "album"
    var busy by remember { mutableStateOf(false) }
    var statusText by remember { mutableStateOf("") }
    var progressFraction by remember { mutableFloatStateOf(0f) }
    var errorMsg by remember { mutableStateOf<String?>(null) }

    LaunchedEffect(Unit) {
        try {
            localAlbums = app.apiClient.albums(kind = "local").albums
            selectedLocalAlbumId = localAlbums.firstOrNull()?.id
        } catch (ce: CancellationException) {
            throw ce
        } catch (e: Throwable) {
            val untrusted = TofuTrustManager.findInCauseChain(e)
            errorMsg = when {
                untrusted != null ->
                    "Server certificate changed or is untrusted. Open gpb to verify it first."
                e is GpbApiException && e.statusCode == 401 ->
                    "Your session expired. Open gpb and sign in again."
                else -> e.message ?: "Could not load local albums."
            }
        }
        try {
            val vst = app.apiClient.vaultStatus()
            vaultUnlocked = vst.unlocked
            if (vst.unlocked) {
                vaultAlbums = app.apiClient.vaultAlbums().albums
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (e: Throwable) {
            val untrusted = TofuTrustManager.findInCauseChain(e)
            when {
                untrusted != null ->
                    errorMsg = "Server certificate changed or is untrusted. Open gpb to verify it first."
                e is GpbApiException && e.statusCode == 401 ->
                    errorMsg = "Your session expired. Open gpb and sign in again."
                errorMsg == null ->
                    errorMsg = e.message ?: "Could not load vault status."
            }
        }
    }

    ModalBottomSheet(onDismissRequest = { if (!busy) onFinish() }) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 22.dp, vertical = 8.dp)
                .padding(bottom = 26.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            Text(
                text = "Send ${uris.size} item${if (uris.size == 1) "" else "s"} to gpb",
                style = MaterialTheme.typography.titleLarge,
                fontWeight = FontWeight.SemiBold
            )

            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                FilterChip(
                    selected = mode == "vault",
                    onClick = { mode = "vault" },
                    leadingIcon = { Icon(Icons.Rounded.Lock, contentDescription = null, modifier = Modifier.size(16.dp)) },
                    label = { Text("Seal into Vault") }
                )
                FilterChip(
                    selected = mode == "album",
                    onClick = { mode = "album" },
                    leadingIcon = { Icon(Icons.Rounded.FolderCopy, contentDescription = null, modifier = Modifier.size(16.dp)) },
                    label = { Text("Local Album") }
                )
            }

            if (mode == "vault") {
                Text(
                    text = if (vaultUnlocked) {
                        "Encrypts directly into the unlocked Vault."
                    } else {
                        "Seals directly into the Vault inbox — works even while locked."
                    },
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant
                )
                if (vaultUnlocked && vaultAlbums.isNotEmpty()) {
                    Row(
                        modifier = Modifier.horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(6.dp)
                    ) {
                        FilterChip(
                            selected = selectedVaultAlbumId == null,
                            onClick = { selectedVaultAlbumId = null },
                            label = { Text("No album") }
                        )
                        vaultAlbums.forEach { va ->
                            FilterChip(
                                selected = selectedVaultAlbumId == va.id,
                                onClick = { selectedVaultAlbumId = va.id },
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
                    enabled = !busy,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = tags,
                    onValueChange = { tags = it },
                    label = { Text("Tags, comma-separated (optional)") },
                    singleLine = true,
                    enabled = !busy,
                    modifier = Modifier.fillMaxWidth()
                )
            } else {
                if (localAlbums.isNotEmpty()) {
                    Row(
                        modifier = Modifier.horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(6.dp)
                    ) {
                        localAlbums.forEach { album ->
                            FilterChip(
                                selected = selectedLocalAlbumId == album.id && newLocalAlbumName.isBlank(),
                                onClick = {
                                    selectedLocalAlbumId = album.id
                                    newLocalAlbumName = ""
                                },
                                label = { Text(album.title) }
                            )
                        }
                    }
                }
                OutlinedTextField(
                    value = newLocalAlbumName,
                    onValueChange = { newLocalAlbumName = it },
                    label = { Text(if (localAlbums.isEmpty()) "New local album name" else "Or create new local album") },
                    singleLine = true,
                    enabled = !busy,
                    modifier = Modifier.fillMaxWidth()
                )
            }

            if (busy) {
                LinearProgressIndicator(
                    progress = { progressFraction.coerceIn(0f, 1f) },
                    modifier = Modifier.fillMaxWidth()
                )
                Text(statusText, style = MaterialTheme.typography.labelMedium)
            }

            if (!errorMsg.isNullOrBlank()) {
                Text(errorMsg!!, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
            }

            Row(
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                modifier = Modifier.fillMaxWidth()
            ) {
                OutlinedButton(
                    onClick = onFinish,
                    enabled = !busy,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.weight(1f)
                ) {
                    Text("Cancel")
                }
                Button(
                    enabled = !busy && (mode == "vault" || selectedLocalAlbumId != null || newLocalAlbumName.isNotBlank()),
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.weight(1f),
                    onClick = {
                        busy = true
                        errorMsg = null
                        scope.launch {
                            try {
                                val sources = uris.map {
                                    MediaDownloader.uploadSourceFromUri(app.contentResolver, it)
                                }
                                if (mode == "vault") {
                                    val onProgress: (Int, Int, String, Long, Long) -> Unit = { idx, count, name, sent, total ->
                                        progressFraction = if (total > 0L) sent.toFloat() / total.toFloat() else 0f
                                        statusText = "${idx + 1}/$count: $name (${formatBytes(sent)})"
                                    }
                                    if (vaultUnlocked) {
                                        app.apiClient.vaultUpload(
                                            files = sources,
                                            albumId = selectedVaultAlbumId,
                                            notes = notes.ifBlank { null },
                                            tags = tags.ifBlank { null },
                                            onProgress = onProgress
                                        )
                                    } else {
                                        app.apiClient.vaultSeal(
                                            files = sources,
                                            albumId = null,
                                            notes = notes.ifBlank { null },
                                            tags = tags.ifBlank { null },
                                            onProgress = onProgress
                                        )
                                    }
                                    Toast.makeText(
                                        app,
                                        "Sealed ${sources.size} item${if (sources.size == 1) "" else "s"} into Vault.",
                                        Toast.LENGTH_SHORT
                                    ).show()
                                } else {
                                    val targetAlbumId = if (newLocalAlbumName.isNotBlank()) {
                                        app.apiClient.createAlbum(newLocalAlbumName.trim()).id
                                    } else {
                                        selectedLocalAlbumId!!
                                    }
                                    app.apiClient.uploadToLocalAlbum(targetAlbumId, sources) { idx, count, name, sent, total ->
                                        progressFraction = if (total > 0L) sent.toFloat() / total.toFloat() else 0f
                                        statusText = "${idx + 1}/$count: $name (${formatBytes(sent)})"
                                    }
                                    Toast.makeText(
                                        app,
                                        "Uploaded ${sources.size} item${if (sources.size == 1) "" else "s"} to local album.",
                                        Toast.LENGTH_SHORT
                                    ).show()
                                }
                                onFinish()
                            } catch (e: Throwable) {
                                val untrusted = TofuTrustManager.findInCauseChain(e)
                                errorMsg = if (untrusted != null) {
                                    "Server certificate changed or is untrusted. Open gpb to verify it first."
                                } else {
                                    e.message ?: "Upload failed."
                                }
                                busy = false
                            }
                        }
                    }
                ) {
                    if (busy) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(18.dp),
                            strokeWidth = 2.dp,
                            color = MaterialTheme.colorScheme.onPrimary
                        )
                    } else {
                        Text(if (mode == "vault") "Seal" else "Upload")
                    }
                }
            }
            if (uris.size == 1) {
                Spacer(Modifier.height(0.dp))
            }
        }
    }
}
