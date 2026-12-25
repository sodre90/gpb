package dev.gpb.app.state

import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.data.PeopleResponse
import dev.gpb.app.data.PeopleSuggestion
import dev.gpb.app.data.PhotosResponse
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

private const val PERSON_PAGE_SIZE = 60
private const val PERSON_IS_GONE = "That person is no longer there."

/** One person's photos, as far as they have been loaded. */
data class PersonPhotos(
    val person: ApiPerson,
    val kind: String = "all",
    val photos: List<ApiItem> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    val nextOffset: Int = 0,
    val loading: Boolean = false,
    val loadingMore: Boolean = false,
    val refreshing: Boolean = false,
    val failed: Boolean = false
) {
    val pageOnItsWay: Boolean get() = loading || loadingMore || refreshing

    fun receiving(answer: PhotosResponse, firstPage: Boolean): PersonPhotos = copy(
        photos = (if (firstPage) answer.items else photos + answer.items).distinctBy { it.mediaKey },
        total = answer.total,
        hasMore = answer.hasMore,
        nextOffset = answer.nextOffset,
        loading = false,
        loadingMore = false,
        refreshing = false,
        failed = false
    )

    /** Photos that left the server's list move everything after them forward, the next page included. */
    fun without(mediaKeys: Set<String>): PersonPhotos {
        val staying = photos.filterNot { it.mediaKey in mediaKeys }
        val gone = photos.size - staying.size
        return copy(
            photos = staying,
            total = (total - gone).coerceAtLeast(0),
            nextOffset = (nextOffset - gone).coerceAtLeast(0)
        )
    }
}

data class PeopleState(
    val open: Boolean = false,
    val people: List<ApiPerson> = emptyList(),
    val suggestions: List<PeopleSuggestion> = emptyList(),
    val scanned: Int = 0,
    val library: Int = 0,
    val showHidden: Boolean = false,
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val changing: Boolean = false,
    val page: PersonPhotos? = null
) {
    val shownPeople: List<ApiPerson> get() = people.filter { showHidden || !it.hidden }

    fun receiving(answer: PeopleResponse): PeopleState {
        val received = answer.people.distinctBy { it.id }
        return copy(
            people = received,
            suggestions = answer.suggestions.distinctBy { it.key },
            scanned = answer.scanned,
            library = answer.library,
            loading = false,
            loaded = true,
            page = page?.let { open ->
                received.find { it.id == open.person.id }?.let { open.copy(person = it) } ?: open
            }
        )
    }

    fun updating(person: ApiPerson): PeopleState = copy(
        people = people.map { if (it.id == person.id) person else it },
        suggestions = suggestions
            .filterNot { person.hidden && it.involves(person.id) }
            .map { it.replacing(person) },
        page = page?.let { if (it.person.id == person.id) it.copy(person = person) else it }
    )

    /** A page put back after others covered it. Whatever was on its way for it then was dropped. */
    fun uncovering(covered: PersonPhotos): PeopleState = copy(
        page = covered.copy(
            person = people.find { it.id == covered.person.id } ?: covered.person,
            loading = false,
            loadingMore = false,
            refreshing = false
        )
    )
}

/**
 * The People screen and one person's photos. A change is shown only once the server has made it, and
 * is followed by a fresh list, which replaces any list asked for before the change.
 *
 * `state.page` is always the page of the topmost [PersonLayer], even while photos lie over it.
 */
class PeopleBrowser(
    private val api: GpbApiClient,
    private val scope: CoroutineScope,
    private val toast: (String) -> Unit,
    private val onFailure: FailureHandler,
    private val layers: Layers = Layers()
) {
    private val _state = MutableStateFlow(PeopleState())
    val state: StateFlow<PeopleState> = _state.asStateFlow()

    private var listJob: Job? = null
    private var pageJob: Job? = null
    private var changeJob: Job? = null

    fun open() {
        _state.update { it.copy(open = true) }
        reload()
    }

    fun close() {
        listJob?.cancel()
        pageJob?.cancel()
        layers.clear()
        _state.update { it.copy(open = false, loading = false, page = null) }
    }

    fun reset() {
        listJob?.cancel()
        pageJob?.cancel()
        changeJob?.cancel()
        layers.clear()
        _state.value = PeopleState()
    }

    fun setShowHidden(showHidden: Boolean) {
        _state.update { it.copy(showHidden = showHidden) }
        reload()
    }

    fun reload() = reloadThen {}

    private fun reloadThen(next: () -> Unit) {
        listJob?.cancel()
        val includeHidden = _state.value.showHidden
        _state.update { it.copy(loading = true) }
        listJob = scope.launch {
            try {
                val answer = api.people(includeHidden)
                _state.update { it.receiving(answer) }
                next()
            } catch (e: Throwable) {
                ensureActive()
                _state.update { it.copy(loading = false) }
                onFailure(e, "Could not load people.") { reloadThen(next) }
            }
        }
    }

    fun openPerson(person: ApiPerson) {
        val tappedInAPhoto = layers.top is ViewerLayer
        layers.pushPerson(_state.value.page)
        _state.update { it.copy(page = PersonPhotos(person)) }
        loadPhotos(reset = true)
        // Their screen offers the others to merge into, and the People screen may never have been open.
        if (tappedInAPhoto) reload()
    }

    fun closePerson() {
        pageJob?.cancel()
        val uncovered = layers.removeTopPerson()
        if (uncovered == null) {
            _state.update { it.copy(page = null) }
            return
        }
        _state.update { it.uncovering(uncovered.page) }
        if (uncovered.needsReload) loadPhotos(reset = true)
    }

    fun setKind(kind: String) {
        val page = _state.value.page?.takeIf { it.kind != kind } ?: return
        _state.update { it.copy(page = PersonPhotos(page.person, kind)) }
        loadPhotos(reset = true)
    }

    fun loadPhotos(reset: Boolean, pullToRefresh: Boolean = false) {
        val current = _state.value
        val page = current.page ?: return
        if (!reset && (page.pageOnItsWay || !page.hasMore || current.changing)) return
        val offset = if (reset) 0 else page.nextOffset

        pageJob?.cancel()
        updatePage {
            it.copy(
                loading = reset && !pullToRefresh,
                refreshing = reset && pullToRefresh,
                loadingMore = !reset,
                failed = pullToRefresh && it.failed
            )
        }
        pageJob = scope.launch {
            try {
                val answer = api.photos(
                    offset = offset,
                    limit = PERSON_PAGE_SIZE,
                    kind = page.kind,
                    person = page.person.id
                )
                updatePage { it.receiving(answer, firstPage = reset) }
            } catch (e: Throwable) {
                ensureActive()
                updatePage { it.copy(loading = false, loadingMore = false, refreshing = false, failed = true) }
                if (e.isNotFound()) {
                    leaveMissingPerson()
                } else {
                    onFailure(e, "Could not load photos.") { loadPhotos(reset) }
                }
            }
        }
    }

    fun rename(personId: Long, name: String) {
        change("Could not save the name.", { rename(personId, name) }) {
            adoptChange(api.patchPerson(personId, name = name.trim()))
        }
    }

    fun setHidden(personId: Long, hidden: Boolean) {
        change("Could not change who is hidden.", { setHidden(personId, hidden) }) {
            adoptChange(api.patchPerson(personId, hidden = hidden))
        }
    }

    fun merge(survivorId: Long, otherId: Long) {
        change("Could not merge them.", { merge(survivorId, otherId) }) {
            adoptMerge(api.mergePeople(survivorId, otherId), otherId)
        }
    }

    fun keepApart(suggestion: PeopleSuggestion) {
        change("Could not keep them apart.", { keepApart(suggestion) }) {
            api.keepPeopleApart(suggestion.a.id, suggestion.b.id)
            applyThenReload { s -> s.copy(suggestions = s.suggestions.filterNot { it.key == suggestion.key }) }
        }
    }

    fun removeFromPerson(personId: Long, mediaKeys: Set<String>) {
        if (mediaKeys.isEmpty() || _state.value.changing) return
        stopNextPage()
        change("Could not take those photos out.", { removeFromPerson(personId, mediaKeys) }) {
            api.removePhotosFromPerson(personId, mediaKeys.toList())
            adoptRemoval(personId, mediaKeys)
        }
    }

    /** Something left the library, a move to the vault for one, and took its faces along. */
    fun libraryChanged() {
        layers.changeCovered { it.copy(outdated = true) }
        val personShown = _state.value.page != null
        if (!_state.value.open && !personShown) {
            forgetPeople()
            return
        }
        reload()
        if (personShown) loadPhotos(reset = true)
    }

    private fun forgetPeople() {
        _state.update { it.copy(people = emptyList(), suggestions = emptyList(), loaded = false) }
    }

    private fun change(fallback: String, retry: () -> Unit, request: suspend () -> Unit) {
        if (_state.value.changing) return
        _state.update { it.copy(changing = true) }
        changeJob = scope.launch {
            try {
                request()
            } catch (e: Throwable) {
                ensureActive()
                if (e.isNotFound()) {
                    toast(PERSON_IS_GONE)
                    libraryChanged()
                } else {
                    onFailure(e, fallback, retry)
                }
            } finally {
                _state.update { it.copy(changing = false) }
            }
        }
    }

    private fun applyThenReload(next: () -> Unit = {}, change: (PeopleState) -> PeopleState) {
        _state.update(change)
        reloadThen(next)
    }

    private fun adoptChange(person: ApiPerson) {
        layers.changeCovered {
            if (it.page.person.id == person.id) it.copy(page = it.page.copy(person = person)) else it
        }
        applyThenReload { it.updating(person) }
    }

    private fun adoptMerge(survivor: ApiPerson, goneId: Long) {
        layers.changeCovered {
            when (it.page.person.id) {
                goneId -> CoveredPage(PersonPhotos(survivor, it.page.kind), outdated = true)
                survivor.id -> CoveredPage(it.page.copy(person = survivor), outdated = true)
                else -> it
            }
        }
        val openId = _state.value.page?.person?.id
        val pageShowsEither = openId == survivor.id || openId == goneId
        applyThenReload { s ->
            s.copy(
                people = s.people.filterNot { it.id == goneId }.map { if (it.id == survivor.id) survivor else it },
                suggestions = s.suggestions.filterNot { it.involves(goneId) || it.involves(survivor.id) },
                page = if (pageShowsEither) s.page?.let { PersonPhotos(survivor, it.kind) } else s.page
            )
        }
        if (pageShowsEither) loadPhotos(reset = true)
    }

    private fun adoptRemoval(personId: Long, mediaKeys: Set<String>) {
        val fewer = { person: ApiPerson ->
            if (person.id == personId) {
                person.copy(photos = (person.photos - mediaKeys.size).coerceAtLeast(0))
            } else {
                person
            }
        }
        layers.changeCovered {
            if (it.page.person.id == personId) CoveredPage(it.page.without(mediaKeys), outdated = true) else it
        }
        val page = _state.value.page?.takeIf { it.person.id == personId }
        val firstPageWasOnItsWay = page != null && (page.loading || page.refreshing)
        val photosLeft = page?.person?.let(fewer)?.photos
        applyThenReload(next = { if (page != null) reloadPageUnlessItHas(photosLeft, personId) }) { s ->
            s.copy(
                people = s.people.map(fewer),
                page = s.page?.let {
                    if (it.person.id == personId) it.without(mediaKeys).copy(person = fewer(it.person)) else it
                }
            )
        }
        val nothingLeftToScroll = page != null && _state.value.page?.photos.isNullOrEmpty()
        if (firstPageWasOnItsWay || nothingLeftToScroll) loadPhotos(reset = true)
    }

    /** The server also takes the person out of every other copy of a photo, which only its count tells. */
    private fun reloadPageUnlessItHas(photos: Int?, personId: Long) {
        val current = _state.value
        if (current.page?.person?.id != personId) return
        if (current.people.find { it.id == personId }?.photos != photos) loadPhotos(reset = true)
    }

    private fun stopNextPage() {
        if (_state.value.page?.loadingMore != true) return
        pageJob?.cancel()
        updatePage { it.copy(loadingMore = false) }
    }

    private fun leaveMissingPerson() {
        closePerson()
        toast(PERSON_IS_GONE)
        reload()
    }

    private fun updatePage(change: (PersonPhotos) -> PersonPhotos) {
        _state.update { it.copy(page = it.page?.let(change)) }
    }

    private fun Throwable.isNotFound(): Boolean = this is GpbApiException && statusCode == 404
}
