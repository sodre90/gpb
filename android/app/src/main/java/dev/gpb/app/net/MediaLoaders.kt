package dev.gpb.app.net

import android.content.Context
import coil.ImageLoader
import coil.annotation.ExperimentalCoilApi
import coil.disk.DiskCache
import coil.memory.MemoryCache
import coil.request.CachePolicy
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient

/**
 * Dual Coil [ImageLoader] setup:
 * - [libraryLoader]: memory + disk cache for fast browsing of backed-up Google/local photos.
 * - [vaultLoader]: memory cache ONLY, with disk cache strictly DISABLED so zero decrypted
 *   vault thumbnails are ever written to flash storage. Call [clearVaultMemoryCache] immediately
 *   on vault lock, app background, and logout.
 */
class MediaLoaders(
    context: Context,
    okHttpClient: OkHttpClient
) {
    private val appContext = context.applicationContext

    val libraryLoader: ImageLoader = ImageLoader.Builder(appContext)
        .okHttpClient(okHttpClient)
        .memoryCache {
            MemoryCache.Builder(appContext)
                .maxSizePercent(0.25)
                .build()
        }
        .diskCache {
            DiskCache.Builder()
                .directory(appContext.cacheDir.resolve("library_thumbs"))
                .maxSizeBytes(128L * 1024L * 1024L)
                .build()
        }
        .crossfade(true)
        .build()

    val vaultLoader: ImageLoader = ImageLoader.Builder(appContext)
        .okHttpClient(okHttpClient)
        .memoryCache {
            MemoryCache.Builder(appContext)
                .maxSizePercent(0.15)
                .build()
        }
        .diskCache(null)
        .diskCachePolicy(CachePolicy.DISABLED)
        .networkCachePolicy(CachePolicy.ENABLED)
        .crossfade(false)
        .build()

    fun clearVaultMemoryCache() {
        vaultLoader.memoryCache?.clear()
    }

    @OptIn(ExperimentalCoilApi::class)
    suspend fun clearLibraryCaches() = withContext(Dispatchers.IO) {
        libraryLoader.memoryCache?.clear()
        libraryLoader.diskCache?.clear()
    }
}
