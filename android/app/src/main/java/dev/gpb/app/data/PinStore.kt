package dev.gpb.app.data

import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.util.Locale

@Serializable
data class PinnedCertificate(
    val host: String,
    val sha256: String,
    val subject: String = "",
    val notBefore: String = "",
    val notAfter: String = "",
    val sans: List<String> = emptyList(),
    val pinnedAtEpochMs: Long = 0L
)

interface PinStore {
    fun get(host: String): PinnedCertificate?
    fun put(pin: PinnedCertificate)
    fun remove(host: String)
    fun all(): List<PinnedCertificate>
}

class InMemoryPinStore : PinStore {
    private val map = LinkedHashMap<String, PinnedCertificate>()

    override fun get(host: String): PinnedCertificate? = synchronized(map) {
        map[normalizeHost(host)]
    }

    override fun put(pin: PinnedCertificate) = synchronized(map) {
        val key = normalizeHost(pin.host)
        map[key] = pin.copy(host = key, sha256 = normalizeFingerprint(pin.sha256))
    }

    override fun remove(host: String) = synchronized(map) {
        map.remove(normalizeHost(host))
        Unit
    }

    override fun all(): List<PinnedCertificate> = synchronized(map) {
        map.values.toList()
    }
}

class SecurePinStore(private val secureStore: SecureStore) : PinStore {
    private val json = Json { ignoreUnknownKeys = true }
    private val lock = Any()

    private fun loadMap(): MutableMap<String, PinnedCertificate> {
        val raw = secureStore.getString(SecureStore.KEY_CERT_PINS) ?: return LinkedHashMap()
        return try {
            val list = json.decodeFromString<List<PinnedCertificate>>(raw)
            LinkedHashMap<String, PinnedCertificate>().apply {
                list.forEach { put(normalizeHost(it.host), it) }
            }
        } catch (_: Exception) {
            LinkedHashMap()
        }
    }

    private fun saveMap(map: Map<String, PinnedCertificate>) {
        secureStore.putString(SecureStore.KEY_CERT_PINS, json.encodeToString(map.values.toList()))
    }

    override fun get(host: String): PinnedCertificate? = synchronized(lock) {
        loadMap()[normalizeHost(host)]
    }

    override fun put(pin: PinnedCertificate) = synchronized(lock) {
        val map = loadMap()
        val key = normalizeHost(pin.host)
        map[key] = pin.copy(host = key, sha256 = normalizeFingerprint(pin.sha256))
        saveMap(map)
    }

    override fun remove(host: String) = synchronized(lock) {
        val map = loadMap()
        if (map.remove(normalizeHost(host)) != null) {
            saveMap(map)
        }
    }

    override fun all(): List<PinnedCertificate> = synchronized(lock) {
        loadMap().values.toList()
    }
}

fun normalizeHost(host: String): String =
    host.trim().trim('[', ']').lowercase(Locale.US)

fun normalizeFingerprint(fp: String): String =
    fp.trim().uppercase(Locale.US)
