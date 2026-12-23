package dev.gpb.app.net

import dev.gpb.app.data.PinStore
import dev.gpb.app.data.PinnedCertificate
import dev.gpb.app.data.normalizeFingerprint
import dev.gpb.app.data.normalizeHost
import okhttp3.internal.tls.OkHostnameVerifier
import java.net.Socket
import java.security.KeyStore
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.CertificateException
import java.security.cert.CertificateExpiredException
import java.security.cert.CertificateNotYetValidException
import java.security.cert.X509Certificate
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLEngine
import javax.net.ssl.SSLSession
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509ExtendedTrustManager
import javax.net.ssl.X509TrustManager

data class CertificateInfo(
    val host: String,
    val sha256: String,
    val subject: String,
    val issuer: String,
    val sans: List<String>,
    val notBefore: String,
    val notAfter: String,
    val hostnameMatches: Boolean,
    val isSelfSigned: Boolean,
    val isExpired: Boolean = false
) {
    fun toPin(nowEpochMs: Long = System.currentTimeMillis()): PinnedCertificate =
        PinnedCertificate(
            host = normalizeHost(host),
            sha256 = normalizeFingerprint(sha256),
            subject = subject,
            notBefore = notBefore,
            notAfter = notAfter,
            sans = sans,
            pinnedAtEpochMs = nowEpochMs
        )
}

class UntrustedCertificateException(
    val certInfo: CertificateInfo,
    val certChanged: Boolean,
    val pinnedSha256: String? = null,
    message: String = if (certChanged) {
        "Certificate changed for ${certInfo.host} — possible MITM or certificate renewal."
    } else {
        "Untrusted certificate for ${certInfo.host}."
    }
) : CertificateException(message)

/**
 * Trust-On-First-Use (TOFU) X.509 trust manager for self-signed home-LAN gpb servers.
 *
 * - If a pin exists for the host, BOTH hostname/SAN match and exact leaf SHA-256 equality are
 *   required (even if a system CA trusts a different certificate).
 * - If no pin exists, system-CA-trusted certificates pass normally; otherwise verification fails
 *   with [UntrustedCertificateException] carrying full certificate details so the user can
 *   explicitly inspect and pin the exact fingerprint.
 */
class TofuTrustManager(
    private val pinStore: PinStore,
    private val systemTrustManager: X509TrustManager = defaultSystemTrustManager()
) : X509ExtendedTrustManager() {

    override fun getAcceptedIssuers(): Array<X509Certificate> =
        systemTrustManager.acceptedIssuers

    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {
        systemTrustManager.checkClientTrusted(chain, authType)
    }

    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String, socket: Socket) {
        systemTrustManager.checkClientTrusted(chain, authType)
    }

    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String, engine: SSLEngine) {
        systemTrustManager.checkClientTrusted(chain, authType)
    }

    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
        throw CertificateException("Hostname is required for TLS certificate verification.")
    }

    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String, socket: Socket) {
        val host = (socket as? SSLSocket)?.handshakeSession?.peerHost
            ?: socket.inetAddress?.hostAddress
        verifyServerChain(chain, authType, host)
    }

    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String, engine: SSLEngine) {
        verifyServerChain(chain, authType, engine.peerHost)
    }

    fun verifyServerChain(chain: Array<X509Certificate>, authType: String, host: String?) {
        if (chain.isEmpty()) {
            throw CertificateException("Server presented an empty certificate chain.")
        }
        val leaf = chain[0]
        val normalizedHost = host?.let(::normalizeHost).orEmpty()
        val info = describeCertificate(normalizedHost.ifEmpty { "unknown" }, leaf)
        val pinned = if (normalizedHost.isNotEmpty()) pinStore.get(normalizedHost) else null

        if (pinned != null) {
            val matchesPin = normalizeFingerprint(info.sha256) == normalizeFingerprint(pinned.sha256)
            if (!matchesPin) {
                throw UntrustedCertificateException(
                    certInfo = info,
                    certChanged = true,
                    pinnedSha256 = pinned.sha256
                )
            }
            if (!info.hostnameMatches) {
                throw CertificateException(
                    "Pinned certificate for $normalizedHost does not match the hostname/SAN."
                )
            }
            try {
                leaf.checkValidity()
            } catch (e: CertificateException) {
                val expired = e is CertificateExpiredException
                throw UntrustedCertificateException(
                    certInfo = info.copy(isExpired = expired),
                    certChanged = true,
                    pinnedSha256 = pinned.sha256,
                    message = if (expired) {
                        "Pinned certificate for $normalizedHost has expired. Renew the server certificate and re-pin it."
                    } else {
                        "Pinned certificate for $normalizedHost is not valid yet."
                    }
                )
            }
            return
        }

        try {
            systemTrustManager.checkServerTrusted(chain, authType)
            return
        } catch (_: CertificateException) {
            throw UntrustedCertificateException(
                certInfo = info,
                certChanged = false,
                pinnedSha256 = null
            )
        }
    }

    fun createSslContext(): SSLContext =
        SSLContext.getInstance("TLS").apply {
            init(null, arrayOf(this@TofuTrustManager), SecureRandom())
        }

    fun createHostnameVerifier(): HostnameVerifier =
        HostnameVerifier { hostname, session ->
            val ok = OkHostnameVerifier.verify(hostname, session)
            ok
        }

    companion object {
        fun defaultSystemTrustManager(): X509TrustManager {
            val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm())
            tmf.init(null as KeyStore?)
            return tmf.trustManagers.filterIsInstance<X509TrustManager>().firstOrNull()
                ?: error("No default X509TrustManager available on this JVM.")
        }

        fun sha256Fingerprint(cert: X509Certificate): String {
            val digest = MessageDigest.getInstance("SHA-256").digest(cert.encoded)
            return digest.joinToString(":") { byte -> "%02X".format(byte) }
        }

        fun extractSans(cert: X509Certificate): List<String> {
            val raw = try {
                cert.subjectAlternativeNames
            } catch (_: Exception) {
                null
            } ?: return emptyList()

            return raw.mapNotNull { entry ->
                if (entry.size < 2) return@mapNotNull null
                val type = entry[0] as? Int ?: return@mapNotNull null
                val value = entry[1]?.toString() ?: return@mapNotNull null
                when (type) {
                    2 -> "DNS:$value"
                    7 -> "IP:$value"
                    else -> null
                }
            }
        }

        fun describeCertificate(host: String, cert: X509Certificate): CertificateInfo {
            val fmt = SimpleDateFormat("yyyy-MM-dd HH:mm 'UTC'", Locale.US).apply {
                timeZone = TimeZone.getTimeZone("UTC")
            }
            val hostnameMatches = if (host.isNotBlank() && host != "unknown") {
                OkHostnameVerifier.verify(host, cert)
            } else {
                false
            }
            val isExpired = try {
                cert.checkValidity()
                false
            } catch (_: CertificateExpiredException) {
                true
            } catch (_: CertificateNotYetValidException) {
                false
            }
            return CertificateInfo(
                host = host,
                sha256 = sha256Fingerprint(cert),
                subject = cert.subjectX500Principal?.name.orEmpty(),
                issuer = cert.issuerX500Principal?.name.orEmpty(),
                sans = extractSans(cert),
                notBefore = fmt.format(Date(cert.notBefore.time)),
                notAfter = fmt.format(Date(cert.notAfter.time)),
                hostnameMatches = hostnameMatches,
                isSelfSigned = cert.subjectX500Principal == cert.issuerX500Principal,
                isExpired = isExpired
            )
        }

        fun findInCauseChain(throwable: Throwable?): UntrustedCertificateException? {
            var current = throwable
            val seen = HashSet<Throwable>()
            while (current != null && seen.add(current)) {
                if (current is UntrustedCertificateException) return current
                current = current.cause
            }
            return null
        }
    }
}
