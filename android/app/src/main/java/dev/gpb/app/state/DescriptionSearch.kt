package dev.gpb.app.state

import dev.gpb.app.data.ApiItem
import dev.gpb.app.net.GpbApiClient
import dev.gpb.app.net.GpbApiException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** What to do with a failed request: sign out, ask about a certificate, or say what went wrong. */
typealias FailureHandler = (error: Throwable, fallback: String, retry: () -> Unit) -> Unit

private const val SEARCH_IS_TURNED_OFF = "Search by description is turned off on the server."
private const val SEARCH_SERVICE_DID_NOT_ANSWER = "The search service did not answer. Try again in a moment."

data class DescriptionSearchState(
    val selected: Boolean = false,
    val draft: String = "",
    val phrase: String = "",
    val kind: String = "all",
    val matches: List<ApiItem> = emptyList(),
    val indexed: Int = 0,
    val library: Int = 0,
    val loading: Boolean = false,
    val refreshing: Boolean = false,
    val problem: String? = null
)

/** Search by description. The server is asked for a submitted phrase only, never while typing. */
class DescriptionSearch(
    private val api: GpbApiClient,
    private val scope: CoroutineScope,
    private val toast: (String) -> Unit,
    private val onFailure: FailureHandler
) {
    private val _state = MutableStateFlow(DescriptionSearchState())
    val state: StateFlow<DescriptionSearchState> = _state.asStateFlow()

    private var job: Job? = null

    fun select(selected: Boolean) {
        _state.update { it.copy(selected = selected) }
    }

    fun type(draft: String) {
        _state.update { it.copy(draft = draft) }
    }

    fun submit() {
        val phrase = _state.value.draft.trim()
        if (phrase.isEmpty()) {
            clear()
            return
        }
        _state.update { it.copy(phrase = phrase) }
        ask()
    }

    fun clear() {
        job?.cancel()
        _state.update { DescriptionSearchState(selected = it.selected, kind = it.kind) }
    }

    fun setKind(kind: String) {
        if (kind == _state.value.kind) return
        _state.update { it.copy(kind = kind) }
        askAgain()
    }

    fun askAgain() {
        if (_state.value.phrase.isNotEmpty()) ask()
    }

    /** For a pull on the screen: what is there stays until the new answer arrives. */
    fun refresh() {
        if (_state.value.phrase.isNotEmpty()) ask(pulled = true)
    }

    fun forget(mediaKeys: Set<String>) {
        _state.update { s -> s.copy(matches = s.matches.filterNot { it.mediaKey in mediaKeys }) }
    }

    fun reset() {
        job?.cancel()
        _state.value = DescriptionSearchState()
    }

    private fun ask(pulled: Boolean = false) {
        val asked = _state.value
        val keptMatches = pulled && asked.matches.isNotEmpty()
        job?.cancel()
        _state.update {
            it.copy(
                matches = if (pulled) it.matches else emptyList(),
                problem = if (pulled) it.problem else null,
                loading = !pulled,
                refreshing = pulled
            )
        }
        job = scope.launch {
            try {
                val answer = api.searchPhotos(asked.phrase, asked.kind)
                _state.update {
                    it.copy(
                        matches = answer.items.distinctBy { item -> item.mediaKey },
                        indexed = answer.indexed,
                        library = answer.library,
                        loading = false,
                        refreshing = false,
                        problem = null
                    )
                }
            } catch (e: Throwable) {
                ensureActive() // a cancelled request that fails still arrives here with its own error
                explainFailure(e, keptMatches)
            }
        }
    }

    private fun explainFailure(error: Throwable, keptMatches: Boolean) {
        val status = (error as? GpbApiException)?.statusCode
        val explanation = when (status) {
            409 -> SEARCH_IS_TURNED_OFF
            503 -> SEARCH_SERVICE_DID_NOT_ANSWER
            else -> "Could not search. ${error.message.orEmpty()}".trim()
        }
        val matchesStillStand = keptMatches && status != 409
        _state.update {
            it.copy(
                matches = if (matchesStillStand) it.matches else emptyList(),
                loading = false,
                refreshing = false,
                problem = explanation.takeUnless { matchesStillStand }
            )
        }
        when (status) {
            409, 503 -> if (matchesStillStand) toast(explanation)
            else -> onFailure(error, "Could not search.") { ask(pulled = keptMatches) }
        }
    }
}
