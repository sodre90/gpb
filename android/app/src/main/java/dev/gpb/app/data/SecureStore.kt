package dev.gpb.app.data

import android.content.Context
import android.content.SharedPreferences
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.GeneralSecurityException
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * Encrypts sensitive client state (server URL, Bearer token, pinned TLS cert fingerprints)
 * with an AES-256-GCM key held in AndroidKeyStore. Vault passphrases and recovery keys are
 * never passed to or persisted by this class.
 */
class SecureStore(context: Context) {

    private val prefs: SharedPreferences =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val keyLock = Any()

    private fun getOrCreateKey(): SecretKey = synchronized(keyLock) {
        val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
        val existing = ks.getEntry(KEY_ALIAS, null) as? KeyStore.SecretKeyEntry
        if (existing != null) return@synchronized existing.secretKey

        val keyGenerator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE_PROVIDER)
        val spec = KeyGenParameterSpec.Builder(
            KEY_ALIAS,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .build()
        keyGenerator.init(spec)
        keyGenerator.generateKey()
    }

    private fun resetKeyAndPrefs() = synchronized(keyLock) {
        try {
            val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
            if (ks.containsAlias(KEY_ALIAS)) {
                ks.deleteEntry(KEY_ALIAS)
            }
        } catch (_: Exception) {
            // Best effort cleanup before regenerating the key.
        }
        prefs.edit().clear().apply()
    }

    private fun encryptAndStore(key: String, value: String) {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, getOrCreateKey())
        val iv = cipher.iv
        val ciphertext = cipher.doFinal(value.toByteArray(Charsets.UTF_8))
        val encoded = Base64.encodeToString(iv, Base64.NO_WRAP) + ":" +
            Base64.encodeToString(ciphertext, Base64.NO_WRAP)
        prefs.edit().putString(key, encoded).apply()
    }

    fun putString(key: String, value: String?) {
        if (value == null) {
            prefs.edit().remove(key).apply()
            return
        }
        try {
            encryptAndStore(key, value)
        } catch (_: GeneralSecurityException) {
            resetKeyAndPrefs()
            encryptAndStore(key, value)
        }
    }

    fun getString(key: String): String? {
        val encoded = prefs.getString(key, null) ?: return null
        val sep = encoded.indexOf(':')
        if (sep <= 0) return null
        return try {
            val iv = Base64.decode(encoded.substring(0, sep), Base64.NO_WRAP)
            val ciphertext = Base64.decode(encoded.substring(sep + 1), Base64.NO_WRAP)
            val cipher = Cipher.getInstance(TRANSFORMATION)
            cipher.init(Cipher.DECRYPT_MODE, getOrCreateKey(), GCMParameterSpec(128, iv))
            String(cipher.doFinal(ciphertext), Charsets.UTF_8)
        } catch (_: Exception) {
            null
        }
    }

    fun putBoolean(key: String, value: Boolean) {
        prefs.edit().putBoolean(key, value).apply()
    }

    fun getBoolean(key: String, default: Boolean): Boolean =
        prefs.getBoolean(key, default)

    fun remove(key: String) {
        prefs.edit().remove(key).apply()
    }

    var serverUrl: String?
        get() = getString(KEY_SERVER_URL)
        set(value) = putString(KEY_SERVER_URL, value)

    var sessionToken: String?
        get() = getString(KEY_SESSION_TOKEN)
        set(value) = putString(KEY_SESSION_TOKEN, value)

    var lockVaultOnBackground: Boolean
        get() = getBoolean(KEY_VAULT_LOCK_BG, true)
        set(value) = putBoolean(KEY_VAULT_LOCK_BG, value)

    var flagSecureEnabled: Boolean
        get() = getBoolean(KEY_VAULT_FLAG_SECURE, true)
        set(value) = putBoolean(KEY_VAULT_FLAG_SECURE, value)

    fun clearSession() {
        remove(KEY_SESSION_TOKEN)
    }

    companion object {
        private const val PREFS_NAME = "gpb_secure_prefs"
        private const val KEYSTORE_PROVIDER = "AndroidKeyStore"
        private const val KEY_ALIAS = "dev.gpb.app.master_key"
        private const val TRANSFORMATION = "AES/GCM/NoPadding"

        const val KEY_SERVER_URL = "server_url"
        const val KEY_SESSION_TOKEN = "session_token"
        const val KEY_CERT_PINS = "cert_pins_json"
        const val KEY_VAULT_LOCK_BG = "vault_lock_bg"
        const val KEY_VAULT_FLAG_SECURE = "vault_flag_secure"
    }
}
