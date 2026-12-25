package dev.gpb.app.state

import dev.gpb.app.data.PhotoInfoResponse
import dev.gpb.app.net.GpbApiClient
import dev.gpb.app.net.GpbApiException
import dev.gpb.app.net.TofuTrustManager
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch

data class PhotoInfoState(
    val mediaKey: String? = null,
    val loading: Boolean = false,
    val info: PhotoInfoResponse? = null,
    val failed: Boolean = false
) {
    /** What is held for another photo counts as not yet known about this one. */
    fun about(key: String): PhotoInfoState =
        if (mediaKey == key) this else PhotoInfoState(mediaKey = key, loading = true)
}

/** What the server says is in the photo whose details are open. Nothing is kept once they close. */
class PhotoInfoLookup(
    private val api: GpbApiClient,
    private val scope: CoroutineScope,
    private val onFailure: FailureHandler
) {
    private val _state = MutableStateFlow(PhotoInfoState())
    val state: StateFlow<PhotoInfoState> = _state.asStateFlow()

    private var job: Job? = null

    fun ask(mediaKey: String) {
        job?.cancel()
        _state.value = PhotoInfoState(mediaKey = mediaKey, loading = true)
        job = scope.launch {
            try {
                val answer = api.photoInfo(mediaKey)
                _state.value = PhotoInfoState(mediaKey = mediaKey, info = answer)
            } catch (e: Throwable) {
                ensureActive()
                explainFailure(mediaKey, e)
            }
        }
    }

    fun forget() {
        job?.cancel()
        _state.value = PhotoInfoState()
    }

    private fun explainFailure(mediaKey: String, error: Throwable) {
        val status = (error as? GpbApiException)?.statusCode
        // An older server and a photo that has gone both answer 404: there is nothing more to say.
        _state.value = PhotoInfoState(mediaKey = mediaKey, failed = status != 404)
        if (status == 401 || TofuTrustManager.findInCauseChain(error) != null) {
            onFailure(error, "Could not ask what is in this photo.") { askAgainIfStillOpen(mediaKey) }
        }
    }

    private fun askAgainIfStillOpen(mediaKey: String) {
        if (_state.value.mediaKey == mediaKey) ask(mediaKey)
    }
}
