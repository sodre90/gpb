package dev.gpb.app.state

import dev.gpb.app.data.ApiItem
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import java.util.UUID

/** A full screen lying over the tabs, or over the layer before it. */
sealed interface Layer {
    val id: String
}

/** Photos full screen, on the one last swiped to. */
data class ViewerLayer(
    override val id: String,
    val items: List<ApiItem>,
    val index: Int,
    val infoOpen: Boolean = false
) : Layer {
    fun without(mediaKeys: Set<String>): ViewerLayer? {
        val staying = items.filterNot { it.mediaKey in mediaKeys }
        if (staying.isEmpty()) return null
        val goneBefore = items.take(index).count { it.mediaKey in mediaKeys }
        return copy(
            items = staying,
            index = (index - goneBefore).coerceIn(0, staying.lastIndex),
            infoOpen = infoOpen && items[index].mediaKey !in mediaKeys
        )
    }
}

/**
 * One person's screen. The topmost one is live in [PeopleBrowser] and holds nothing here; each one
 * beneath it keeps its page, to be put back as it was.
 */
data class PersonLayer(
    override val id: String,
    val covered: CoveredPage? = null
) : Layer

data class CoveredPage(val page: PersonPhotos, val outdated: Boolean = false) {
    val needsReload: Boolean get() = outdated || page.loading || page.refreshing
}

/**
 * What lies on top of what: photos, a person tapped in one of them, their photos, and so on. The tab
 * underneath never changes. Person layers come and go through [PeopleBrowser], which owns their pages.
 */
class Layers {
    private val _stack = MutableStateFlow<List<Layer>>(emptyList())
    val stack: StateFlow<List<Layer>> = _stack.asStateFlow()

    val top: Layer? get() = _stack.value.lastOrNull()

    private val topmostPerson: PersonLayer? get() = _stack.value.filterIsInstance<PersonLayer>().lastOrNull()

    fun openViewer(items: List<ApiItem>, index: Int) {
        if (top is ViewerLayer) return
        _stack.update { it + ViewerLayer(newId(), items, index) }
    }

    fun showPage(viewerId: String, index: Int) = changeViewer(viewerId) { it.copy(index = index) }

    fun setInfoOpen(viewerId: String, open: Boolean) = changeViewer(viewerId) { it.copy(infoOpen = open) }

    fun closeViewer(viewerId: String) = remove(viewerId)

    /**
     * For photos that left the library: nothing covered goes on holding them. The layer on top keeps
     * its list, so that a move finishing in the background never swaps the photo being looked at.
     */
    fun forget(mediaKeys: Set<String>) {
        val onTop = top?.id
        _stack.update { layers ->
            layers.mapNotNull { if (it is ViewerLayer && it.id != onTop) it.without(mediaKeys) else it }
        }
        changeCovered { it.copy(page = it.page.without(mediaKeys), outdated = true) }
    }

    fun clear() {
        _stack.value = emptyList()
    }

    /** Puts a person's screen on top. One that is on top already is simply taken over. */
    internal fun pushPerson(livePage: PersonPhotos?) {
        if (top is PersonLayer) return
        topmostPerson?.let { keep(it.id, livePage?.let(::CoveredPage)) }
        _stack.update { it + PersonLayer(newId()) }
    }

    /**
     * Takes the live person screen off, even from under a viewer, and hands back the page of the one
     * beneath it, which is the live one from now on.
     */
    internal fun removeTopPerson(): CoveredPage? {
        topmostPerson?.let { remove(it.id) }
        val uncovered = topmostPerson ?: return null
        keep(uncovered.id, null)
        return uncovered.covered
    }

    internal fun changeCovered(change: (CoveredPage) -> CoveredPage) {
        _stack.update { layers ->
            layers.map { if (it is PersonLayer) it.copy(covered = it.covered?.let(change)) else it }
        }
    }

    private fun keep(personLayerId: String, covered: CoveredPage?) {
        _stack.update { layers ->
            layers.map { if (it is PersonLayer && it.id == personLayerId) it.copy(covered = covered) else it }
        }
    }

    private fun changeViewer(viewerId: String, change: (ViewerLayer) -> ViewerLayer) {
        _stack.update { layers ->
            layers.map { if (it is ViewerLayer && it.id == viewerId) change(it) else it }
        }
    }

    private fun remove(layerId: String) {
        _stack.update { layers -> layers.filterNot { it.id == layerId } }
    }

    // Saved scroll and page positions can outlive the process, so ids must not start over in the next.
    private fun newId(): String = UUID.randomUUID().toString()
}
