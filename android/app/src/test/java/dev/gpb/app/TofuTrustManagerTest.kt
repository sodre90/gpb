package dev.gpb.app

import dev.gpb.app.data.InMemoryPinStore
import dev.gpb.app.net.GpbApiClient
import dev.gpb.app.net.TofuTrustManager
import dev.gpb.app.net.UntrustedCertificateException
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HeldCertificate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.security.cert.CertificateException
import java.util.concurrent.TimeUnit

class TofuTrustManagerTest {

    private fun selfSignedCert(host: String, cn: String = "gpb.local"): HeldCertificate =
        HeldCertificate.Builder()
            .commonName(cn)
            .addSubjectAlternativeName(host)
            .build()

    @Test
    fun untrustedCertThrowsWithFormattedFingerprintAndSans() {
        val pinStore = InMemoryPinStore()
        val trustManager = TofuTrustManager(pinStore)
        val cert = selfSignedCert("192.168.1.10")
        val expectedFp = TofuTrustManager.sha256Fingerprint(cert.certificate)

        try {
            trustManager.verifyServerChain(arrayOf(cert.certificate), "RSA", "192.168.1.10")
            fail("Expected UntrustedCertificateException")
        } catch (e: UntrustedCertificateException) {
            assertFalse(e.certChanged)
            assertEquals("192.168.1.10", e.certInfo.host)
            assertEquals(expectedFp, e.certInfo.sha256)
            assertTrue(e.certInfo.sha256.matches(Regex("([0-9A-F]{2}:){31}[0-9A-F]{2}")))
            assertTrue(e.certInfo.sans.contains("IP:192.168.1.10"))
            assertTrue(e.certInfo.hostnameMatches)
            assertTrue(e.certInfo.isSelfSigned)
        }
    }

    @Test
    fun pinnedCertPassesWhenFingerprintAndSanMatch() {
        val pinStore = InMemoryPinStore()
        val trustManager = TofuTrustManager(pinStore)
        val cert = selfSignedCert("192.168.1.10")
        val info = TofuTrustManager.describeCertificate("192.168.1.10", cert.certificate)
        pinStore.put(info.toPin())

        trustManager.verifyServerChain(arrayOf(cert.certificate), "RSA", "192.168.1.10")
    }

    @Test
    fun changedCertIsRejectedWithChangedFlagAndPreviousFingerprint() {
        val pinStore = InMemoryPinStore()
        val trustManager = TofuTrustManager(pinStore)
        val original = selfSignedCert("192.168.1.10")
        val replacement = selfSignedCert("192.168.1.10")
        val origInfo = TofuTrustManager.describeCertificate("192.168.1.10", original.certificate)
        val replFp = TofuTrustManager.sha256Fingerprint(replacement.certificate)
        pinStore.put(origInfo.toPin())

        try {
            trustManager.verifyServerChain(arrayOf(replacement.certificate), "RSA", "192.168.1.10")
            fail("Expected UntrustedCertificateException for changed cert")
        } catch (e: UntrustedCertificateException) {
            assertTrue(e.certChanged)
            assertEquals(origInfo.sha256, e.pinnedSha256)
            assertEquals(replFp, e.certInfo.sha256)
            assertTrue(e.message!!.contains("MITM"))
        }
    }

    @Test
    fun pinnedCertWithMismatchedSanIsRejected() {
        val pinStore = InMemoryPinStore()
        val trustManager = TofuTrustManager(pinStore)
        val cert = selfSignedCert("192.168.1.200")
        val info = TofuTrustManager.describeCertificate("192.168.1.10", cert.certificate)
        assertFalse(info.hostnameMatches)
        pinStore.put(info.toPin())

        try {
            trustManager.verifyServerChain(arrayOf(cert.certificate), "RSA", "192.168.1.10")
            fail("Expected CertificateException for SAN mismatch")
        } catch (e: CertificateException) {
            assertTrue(e.message!!.contains("hostname/SAN"))
        }
    }

    @Test
    fun emptyChainThrowsCertificateException() {
        val trustManager = TofuTrustManager(InMemoryPinStore())
        try {
            trustManager.verifyServerChain(emptyArray(), "RSA", "192.168.1.10")
            fail("Expected CertificateException")
        } catch (_: CertificateException) {
            // Expected.
        }
    }

    @Test
    fun twoArgCheckServerTrustedFailsClosedWithoutHostname() {
        val trustManager = TofuTrustManager(InMemoryPinStore())
        val cert = selfSignedCert("192.168.1.10")
        try {
            trustManager.checkServerTrusted(arrayOf(cert.certificate), "RSA")
            fail("Expected CertificateException when hostname is missing")
        } catch (e: CertificateException) {
            assertTrue(e.message!!.contains("Hostname is required"))
        }
    }

    @Test
    fun expiredPinnedCertThrowsUntrustedWithExpiredFlag() {
        val pinStore = InMemoryPinStore()
        val trustManager = TofuTrustManager(pinStore)
        val now = System.currentTimeMillis()
        val expiredCert = HeldCertificate.Builder()
            .commonName("gpb.local")
            .addSubjectAlternativeName("192.168.1.10")
            .validityInterval(now - TimeUnit.DAYS.toMillis(30), now - TimeUnit.DAYS.toMillis(1))
            .build()
        val info = TofuTrustManager.describeCertificate("192.168.1.10", expiredCert.certificate)
        assertTrue(info.isExpired)
        pinStore.put(info.toPin())

        try {
            trustManager.verifyServerChain(arrayOf(expiredCert.certificate), "RSA", "192.168.1.10")
            fail("Expected UntrustedCertificateException for expired pinned cert")
        } catch (e: UntrustedCertificateException) {
            assertTrue(e.certInfo.isExpired)
            assertTrue(e.certChanged)
            assertTrue(e.message!!.contains("expired"))
        }
    }

    @Test
    fun apiClientResolveUrlRejectsCrossOriginAndAuthInterceptorGuardsOriginAndLogin() {
        val server = MockWebServer()
        val otherServer = MockWebServer()
        server.start()
        otherServer.start()
        try {
            val baseUrl = server.url("/").toString().trimEnd('/')
            val otherUrl = otherServer.url("/api/v1/status").toString()
            val apiClient = GpbApiClient(
                trustManager = TofuTrustManager(InMemoryPinStore()),
                tokenProvider = { "secret-token" },
                baseUrlProvider = { baseUrl }
            )

            assertEquals("$baseUrl/thumb/k1", apiClient.resolveUrl("/thumb/k1"))
            assertEquals("$baseUrl/thumb/k1", apiClient.resolveUrl("$baseUrl/thumb/k1"))

            try {
                apiClient.resolveUrl(otherUrl)
                fail("Expected IllegalArgumentException for cross-origin URL")
            } catch (e: IllegalArgumentException) {
                assertTrue(e.message!!.contains("cross-origin"))
            }

            server.enqueue(MockResponse().setBody("{}"))
            server.enqueue(MockResponse().setBody("{}"))
            otherServer.enqueue(MockResponse().setBody("{}"))

            // Same-origin non-login request gets Bearer token.
            apiClient.okHttpClient.newCall(
                Request.Builder().url("$baseUrl/api/v1/status").build()
            ).execute().close()
            assertEquals("Bearer secret-token", server.takeRequest().getHeader("Authorization"))

            // Same-origin /api/v1/login does NOT get Bearer token.
            apiClient.okHttpClient.newCall(
                Request.Builder().url("$baseUrl/api/v1/login").build()
            ).execute().close()
            assertNull(server.takeRequest().getHeader("Authorization"))

            // Cross-origin request does NOT get Bearer token.
            apiClient.okHttpClient.newCall(
                Request.Builder().url(otherUrl).build()
            ).execute().close()
            assertNull(otherServer.takeRequest().getHeader("Authorization"))
        } finally {
            server.shutdown()
            otherServer.shutdown()
        }
    }
}
