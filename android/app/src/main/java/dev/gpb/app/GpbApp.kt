package dev.gpb.app

import android.app.Application
import dev.gpb.app.data.SecurePinStore
import dev.gpb.app.data.SecureStore
import dev.gpb.app.net.GpbApiClient
import dev.gpb.app.net.MediaDownloader
import dev.gpb.app.net.MediaLoaders
import dev.gpb.app.net.TofuTrustManager

class GpbApp : Application() {
    lateinit var secureStore: SecureStore
        private set
    lateinit var pinStore: SecurePinStore
        private set
    lateinit var trustManager: TofuTrustManager
        private set
    lateinit var apiClient: GpbApiClient
        private set
    lateinit var mediaLoaders: MediaLoaders
        private set
    lateinit var downloader: MediaDownloader
        private set

    override fun onCreate() {
        super.onCreate()
        secureStore = SecureStore(this)
        pinStore = SecurePinStore(secureStore)
        trustManager = TofuTrustManager(pinStore)
        apiClient = GpbApiClient(
            trustManager = trustManager,
            tokenProvider = { secureStore.sessionToken },
            baseUrlProvider = { secureStore.serverUrl }
        )
        mediaLoaders = MediaLoaders(this, apiClient.okHttpClient)
        downloader = MediaDownloader(this, apiClient)
    }
}
