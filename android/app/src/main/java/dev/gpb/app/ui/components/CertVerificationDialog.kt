package dev.gpb.app.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.GppBad
import androidx.compose.material.icons.rounded.VerifiedUser
import androidx.compose.material.icons.rounded.Warning
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.gpb.app.state.CertPromptState

@Composable
fun CertVerificationDialog(
    prompt: CertPromptState,
    onTrustAndPin: () -> Unit,
    onDismiss: () -> Unit
) {
    val info = prompt.info
    val isChanged = prompt.certChanged

    AlertDialog(
        onDismissRequest = onDismiss,
        icon = {
            Icon(
                imageVector = if (isChanged) Icons.Rounded.GppBad else Icons.Rounded.VerifiedUser,
                contentDescription = null,
                tint = if (isChanged) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.primary,
                modifier = Modifier.size(32.dp)
            )
        },
        title = {
            Text(
                text = when {
                    isChanged && info.isExpired -> "Pinned certificate expired"
                    info.isExpired -> "Server certificate expired"
                    isChanged -> "Certificate changed"
                    else -> "Verify server certificate"
                }
            )
        },
        text = {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                if (isChanged) {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Row(
                            modifier = Modifier.padding(12.dp),
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalAlignment = Alignment.Top
                        ) {
                            Icon(
                                Icons.Rounded.Warning,
                                contentDescription = null,
                                tint = MaterialTheme.colorScheme.error,
                                modifier = Modifier.size(18.dp)
                            )
                            Text(
                                text = if (info.isExpired) {
                                    "The pinned certificate for ${info.host} expired on ${info.notAfter}. Renew the server certificate and re-pin it after verifying the new fingerprint."
                                } else {
                                    "Possible MITM attack or certificate renewal. The certificate presented by ${info.host} does not match the fingerprint you previously pinned."
                                },
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onErrorContainer
                            )
                        }
                    }
                } else {
                    Text(
                        text = "${info.host} presented a certificate that is not signed by a system CA (common for self-signed home LAN gpb servers). Verify this SHA-256 fingerprint matches your server before pinning it.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }

                if (!info.hostnameMatches) {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer.copy(alpha = 0.7f),
                        shape = RoundedCornerShape(10.dp),
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Text(
                            text = "Hostname/SAN mismatch: \"${info.host}\" is not listed in the certificate's Subject Alternative Names. Strict pinning requires a matching SAN.",
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onErrorContainer,
                            modifier = Modifier.padding(10.dp)
                        )
                    }
                }

                FingerprintBlock(
                    label = if (isChanged) "New SHA-256 fingerprint" else "SHA-256 fingerprint",
                    value = info.sha256
                )

                if (isChanged && !prompt.pinnedSha256.isNullOrBlank()) {
                    FingerprintBlock(
                        label = "Previously pinned SHA-256",
                        value = prompt.pinnedSha256
                    )
                }

                DetailRow("Host", info.host)
                if (info.subject.isNotBlank()) DetailRow("Subject", info.subject)
                DetailRow("SANs", info.sans.ifEmpty { listOf("None") }.joinToString(", "))
                DetailRow("Valid from", info.notBefore)
                DetailRow("Valid until", info.notAfter)
            }
        },
        confirmButton = {
            Button(
                onClick = onTrustAndPin,
                enabled = info.hostnameMatches && !info.isExpired,
                colors = if (isChanged) {
                    ButtonDefaults.buttonColors(containerColor = MaterialTheme.colorScheme.error)
                } else {
                    ButtonDefaults.buttonColors()
                }
            ) {
                Text(if (isChanged) "Replace pin" else "Trust & pin")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text("Cancel")
            }
        }
    )
}

@Composable
private fun FingerprintBlock(label: String, value: String) {
    Column(modifier = Modifier.fillMaxWidth()) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            fontWeight = FontWeight.SemiBold
        )
        Spacer(Modifier.height(4.dp))
        Text(
            text = value,
            style = MaterialTheme.typography.labelMedium.copy(fontFamily = FontFamily.Monospace),
            color = MaterialTheme.colorScheme.onSurface,
            modifier = Modifier
                .fillMaxWidth()
                .background(
                    color = MaterialTheme.colorScheme.surfaceVariant,
                    shape = RoundedCornerShape(10.dp)
                )
                .padding(10.dp)
        )
    }
}

@Composable
private fun DetailRow(label: String, value: String) {
    Column(modifier = Modifier.fillMaxWidth()) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant
        )
        Text(
            text = value,
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurface
        )
    }
}
