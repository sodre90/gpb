package dev.gpb.app

import dev.gpb.app.data.ApiItem
import dev.gpb.app.data.ApiPerson
import dev.gpb.app.state.Layers
import dev.gpb.app.state.PeopleBrowser
import dev.gpb.app.state.PersonLayer
import dev.gpb.app.state.ViewerLayer
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.ConcurrentHashMap

private const val ANNA = 1L
private const val BELA = 2L
private const val PEOPLE_PATH = "/api/v1/people"
private const val PERSON_IS_GONE = "That person is no longer there."

/** As much of a server as people's screens need: who there is, and which photos show them. */
private class Library {
    val names = ConcurrentHashMap(mapOf(ANNA to "Anna", BELA to "Bela"))
    val photos = ConcurrentHashMap(mapOf(ANNA to listOf("a1", "a2", "a3"), BELA to listOf("b1", "a2")))
    val hidden: MutableSet<Long> = ConcurrentHashMap.newKeySet()

    @Volatile
    var pageSize = 60

    @Volatile
    var holdBack: Pair<String, Gate>? = null

    fun answer(seen: Seen): MockResponse {
        val held = holdBack?.takeIf { (part, _) -> part in seen.path }
        val response = respond(seen)
        return held?.second?.then(response) ?: response
    }

    fun person(id: Long) = ApiPerson(id = id, name = names.getValue(id), photos = photos.getValue(id).size)

    private fun respond(seen: Seen): MockResponse {
        val path = seen.path.substringBefore('?')
        return when {
            path == "/api/v1/photos" -> page(seen.path)
            seen.method == "GET" -> people(everybody = parameter(seen.path, "hidden") == "1")
            path.endsWith("/merge") -> merge(into = idIn(path), other = seen.body.filter(Char::isDigit).toLong())
            path.endsWith("/remove-photos") -> remove(idIn(path), seen.body)
            else -> patch(idIn(path), seen.body)
        }
    }

    private fun idIn(path: String) = path.removePrefix("$PEOPLE_PATH/").substringBefore('/').toLong()

    private fun parameter(path: String, name: String) =
        Regex("[?&]$name=([^&]*)").find(path)?.groupValues?.get(1).orEmpty()

    private fun page(path: String): MockResponse {
        val keys = photos[parameter(path, "person").toLong()] ?: return errorAnswer(404)
        val offset = parameter(path, "offset").toInt()
        val shown = keys.drop(offset).take(pageSize)
        val next = offset + shown.size
        return jsonAnswer(
            """{"items":${itemsJson(shown)},"total":${keys.size},"has_more":${next < keys.size},"next_offset":$next}"""
        )
    }

    private fun people(everybody: Boolean): MockResponse {
        val listed = names.keys.sorted().filter { everybody || it !in hidden }
        return jsonAnswer("""{"people":${listed.joinToString(",", "[", "]") { json(it) }}}""")
    }

    private fun json(id: Long) =
        """{"id":$id,"name":"${names[id]}","photos":${photos[id]?.size ?: 0},"hidden":${id in hidden}}"""

    private fun merge(into: Long, other: Long): MockResponse {
        photos[into] = (photos.getValue(into) + photos.getValue(other)).distinct()
        forgetPerson(other)
        return jsonAnswer(json(into))
    }

    private fun remove(id: Long, body: String): MockResponse {
        val staying = photos.getValue(id).filterNot { "\"$it\"" in body }
        if (staying.isEmpty()) forgetPerson(id) else photos[id] = staying
        return noContentAnswer()
    }

    private fun patch(id: Long, body: String): MockResponse {
        Regex("\"name\":\"([^\"]*)\"").find(body)?.let { names[id] = it.groupValues[1] }
        if ("\"hidden\":true" in body) hidden.add(id)
        if ("\"hidden\":false" in body) hidden.remove(id)
        return jsonAnswer(json(id))
    }

    fun forgetPerson(id: Long) {
        names.remove(id)
        photos.remove(id)
    }
}

/** The layers and the people's screens, driven the way the app's own screens drive them. */
private class Screens(val thread: OneThread, val library: Library) {
    val layers = Layers()
    val people = PeopleBrowser(thread.server.client, thread.scope, thread.toast, thread.onFailure, layers)

    private val viewer get() = layers.top as ViewerLayer
    private val page get() = people.state.value.page!!

    fun onScreen(): String = when (val top = layers.top) {
        is ViewerLayer -> "photo ${top.items[top.index].mediaKey}" + if (top.infoOpen) " with details" else ""
        is PersonLayer -> "${page.person.name}: ${page.photos.joinToString(" ") { it.mediaKey }}"
        null -> if (people.state.value.open) "people" else "tabs"
    }

    fun back() {
        when (val top = layers.top) {
            is ViewerLayer -> if (top.infoOpen) layers.setInfoOpen(top.id, false) else layers.closeViewer(top.id)
            is PersonLayer -> people.closePerson()
            null -> people.close()
        }
    }

    fun openPhotos(vararg keys: String, at: Int = 0) = layers.openViewer(keys.map { ApiItem(it) }, at)

    fun openFromPage(index: Int) = layers.openViewer(page.photos, index)

    fun swipeTo(index: Int) = layers.showPage(viewer.id, index)

    suspend fun tapInDetails(id: Long) {
        layers.setInfoOpen(viewer.id, true)
        people.openPerson(library.person(id))
        thread.settle()
    }

    suspend fun openFromThePeopleList(id: Long) {
        people.open()
        thread.settle()
        people.openPerson(library.person(id))
        thread.settle()
    }

    fun pageRequestsFor(id: Long) = thread.server.requests.count { it.path.endsWith("&person=$id") }
}

private fun withScreens(test: suspend Screens.() -> Unit) = onOneThread {
    val library = Library()
    server.answer = library::answer
    Screens(this, library).test()
}

class LayersTest {

    @Test
    fun anAlbumsPhotoToAPersonAndBackToTheAlbum() = withScreens {
        openPhotos("x1", "x2", "x3")
        swipeTo(1)

        tapInDetails(ANNA)
        assertEquals("Anna: a1 a2 a3", onScreen())
        back()
        assertEquals("photo x2 with details", onScreen())
        back()
        assertEquals("photo x2", onScreen())
        back()

        assertEquals("tabs", onScreen())
        assertNull(people.state.value.page)
    }

    @Test
    fun fromThePeopleListThroughTwoPeopleAndAllTheWayOut() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        swipeTo(1)
        tapInDetails(BELA)
        assertEquals("Bela: b1 a2", onScreen())
        openFromPage(0)
        assertEquals("photo b1", onScreen())

        back()
        assertEquals("Bela: b1 a2", onScreen())
        back()
        assertEquals("photo a2 with details", onScreen())
        back()
        assertEquals("photo a2", onScreen())
        back()
        assertEquals("Anna: a1 a2 a3", onScreen())
        back()
        assertEquals("people", onScreen())
        back()
        assertEquals("tabs", onScreen())
    }

    @Test
    fun tappingThePersonWhoseOwnPhotoThisIsStacksThemTwice() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(2)

        tapInDetails(ANNA)
        assertEquals("Anna: a1 a2 a3", onScreen())
        back()
        assertEquals("photo a3 with details", onScreen())
        back()
        back()
        assertEquals("Anna: a1 a2 a3", onScreen())
        back()
        assertEquals("people", onScreen())
    }

    @Test
    fun aCoveredPageComesBackWithEverythingLoadedAndAsksForNothing() = withScreens {
        library.pageSize = 2
        openFromThePeopleList(ANNA)
        people.loadPhotos(reset = false)
        thread.settle()
        openFromPage(2)
        tapInDetails(BELA)
        val askedBefore = pageRequestsFor(ANNA)

        back()
        back()
        back()
        thread.settle()

        assertEquals("Anna: a1 a2 a3", onScreen())
        assertEquals(askedBefore, pageRequestsFor(ANNA))
    }

    @Test
    fun aPageCoveredWhileItsNextPageWasOnItsWayCanStillLoadIt() = withScreens {
        library.pageSize = 2
        openFromThePeopleList(ANNA)
        val gate = Gate()
        library.holdBack = "offset=2&limit=60&kind=all&person=1" to gate
        people.loadPhotos(reset = false)
        thread.until { pageRequestsFor(ANNA) == 2 }

        openFromPage(0)
        layers.setInfoOpen((layers.top as ViewerLayer).id, true)
        people.openPerson(library.person(BELA))
        back()
        library.holdBack = null
        gate.open()
        thread.settle()
        back()
        back()

        assertEquals("Anna: a1 a2", onScreen())
        assertTrue(!people.state.value.page!!.loadingMore)
        people.loadPhotos(reset = false)
        thread.settle()
        assertEquals("Anna: a1 a2 a3", onScreen())
    }

    @Test
    fun aPageCoveredWhileItWasRefreshingIsAskedForAgain() = withScreens {
        openFromThePeopleList(ANNA)
        val gate = Gate()
        library.holdBack = "person=1" to gate
        people.loadPhotos(reset = true, pullToRefresh = true)
        thread.until { pageRequestsFor(ANNA) == 2 }

        openFromPage(0)
        layers.setInfoOpen((layers.top as ViewerLayer).id, true)
        people.openPerson(library.person(BELA))
        library.holdBack = null
        back()
        back()
        back()
        gate.open()
        thread.settle()

        assertEquals("Anna: a1 a2 a3", onScreen())
        assertEquals(3, pageRequestsFor(ANNA))
        assertTrue(!people.state.value.page!!.refreshing)
    }

    @Test
    fun aPersonTappedInAPhotoCanBeMergedIntoSomebodyWithThePeopleScreenNeverOpened() = withScreens {
        openPhotos("x1")

        tapInDetails(ANNA)

        assertEquals(listOf(ANNA, BELA), people.state.value.shownPeople.map { it.id })
    }

    @Test
    fun afterAPersonIsMergedAwayOnTheirScreenBackLandsOnThePhoto() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)

        people.merge(survivorId = ANNA, otherId = BELA)
        thread.settle()
        assertEquals("Anna: a1 a2 a3 b1", onScreen())
        back()

        assertEquals("photo x1 with details", onScreen())
    }

    @Test
    fun afterAPersonIsHiddenOnTheirScreenBackLandsOnThePhoto() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)

        people.setHidden(BELA, true)
        thread.settle()

        assertEquals("Bela: b1 a2", onScreen())
        assertTrue(people.state.value.page!!.person.hidden)
        back()
        assertEquals("photo x1 with details", onScreen())
    }

    @Test
    fun aPersonHiddenOnTopIsHiddenOnTheirCoveredScreenToo() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)
        openFromPage(0)
        tapInDetails(BELA)

        people.setHidden(BELA, true)
        thread.settle()
        repeat(3) { back() }
        thread.settle()

        assertEquals("Bela: b1 a2", onScreen())
        assertTrue(people.state.value.page!!.person.hidden)
    }

    @Test
    fun aPersonLeftWithoutPhotosGivesWayToThePhoto() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)

        people.removeFromPerson(BELA, setOf("b1", "a2"))
        thread.settle()

        assertEquals("photo x1 with details", onScreen())
        assertEquals(listOf(PERSON_IS_GONE), thread.toasts)
    }

    @Test
    fun aPersonWhoGoesWhileTheirPhotoIsOpenLeavesNoScreenBehind() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)
        openFromPage(0)

        library.forgetPerson(BELA)
        people.libraryChanged()
        thread.settle()

        assertEquals("photo b1", onScreen())
        back()
        assertEquals("photo x1 with details", onScreen())
    }

    @Test
    fun aCoveredPersonFoundGoneOnTheWayBackGivesWayToThePhotoBeneath() = withScreens {
        openPhotos("x1")
        tapInDetails(BELA)
        openFromPage(0)
        tapInDetails(ANNA)
        library.forgetPerson(BELA)
        people.libraryChanged()
        thread.settle()

        back()
        thread.settle()
        assertEquals("photo b1 with details", onScreen())
        back()
        back()

        assertEquals("photo x1 with details", onScreen())
        assertTrue(PERSON_IS_GONE in thread.toasts)
    }

    @Test
    fun aRenameOnTheScreenAboveShowsOnTheCoveredOne() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        tapInDetails(ANNA)

        people.rename(ANNA, "Annie")
        thread.settle()
        back()
        back()
        back()

        assertEquals("Annie: a1 a2 a3", onScreen())
    }

    @Test
    fun aMergeAboveACoveredPersonShowsTheirNewPhotos() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        tapInDetails(BELA)

        people.merge(survivorId = ANNA, otherId = BELA)
        thread.settle()
        back()
        back()
        back()
        thread.settle()

        assertEquals("Anna: a1 a2 a3 b1", onScreen())
    }

    @Test
    fun aCoveredPersonMergedAwayAboveBecomesWhoeverStayed() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        tapInDetails(ANNA)

        people.merge(survivorId = BELA, otherId = ANNA)
        thread.settle()
        back()
        back()
        back()
        thread.settle()

        assertEquals("Bela: b1 a2 a1 a3", onScreen())
        assertTrue(thread.toasts.isEmpty())
    }

    @Test
    fun photosTakenOutOfAPersonAboveLeaveTheirCoveredPageToo() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(1)
        tapInDetails(ANNA)

        people.removeFromPerson(ANNA, setOf("a1"))
        thread.settle()
        back()
        back()
        back()
        thread.settle()

        assertEquals("Anna: a2 a3", onScreen())
    }

    @Test
    fun aPhotoMovedToTheVaultLeavesEveryLayerBeneath() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        swipeTo(2)
        tapInDetails(BELA)
        openFromPage(1)
        val movingFrom = (layers.top as ViewerLayer).id

        library.photos[ANNA] = listOf("a1", "a3")
        library.photos[BELA] = listOf("b1")
        layers.forget(setOf("a2"))
        people.libraryChanged()
        layers.closeViewer(movingFrom)
        thread.settle()

        assertEquals("Bela: b1", onScreen())
        back()
        assertEquals("photo a3 with details", onScreen())
        back()
        back()
        thread.settle()
        assertEquals("Anna: a1 a3", onScreen())
    }

    @Test
    fun photosMovedInTheBackgroundDoNotShiftTheOneBeingLookedAt() = withScreens {
        openPhotos("x1", "x2", "x3", at = 2)
        val before = layers.stack.value

        layers.forget(setOf("x1"))

        assertEquals(before, layers.stack.value)
        assertEquals("photo x3", onScreen())
    }

    @Test
    fun aCoveredViewerLosesMovedPhotosAndStaysOnItsOwn() = withScreens {
        openPhotos("x1", "x2", "x3", at = 2)
        tapInDetails(ANNA)

        layers.forget(setOf("x1"))
        back()

        assertEquals("photo x3 with details", onScreen())
        assertEquals(listOf("x2", "x3"), (layers.top as ViewerLayer).items.map { it.mediaKey })
    }

    @Test
    fun theDetailsOfAMovedPhotoDoNotReopenOnItsNeighbour() = withScreens {
        openPhotos("x1", "x2", "x3", at = 1)
        tapInDetails(ANNA)

        layers.forget(setOf("x2"))
        back()

        assertEquals("photo x3", onScreen())
    }

    @Test
    fun aCoveredViewerLeftWithNoPhotosIsDropped() = withScreens {
        openPhotos("x1")
        tapInDetails(ANNA)

        layers.forget(setOf("x1"))
        back()

        assertEquals("tabs", onScreen())
    }

    @Test
    fun aSecondTapBeforeTheScreenChangesStacksNothingMore() = withScreens {
        openPhotos("x1")
        openPhotos("x1")
        layers.setInfoOpen((layers.top as ViewerLayer).id, true)

        people.openPerson(library.person(ANNA))
        people.openPerson(library.person(ANNA))
        thread.settle()

        assertEquals(2, layers.stack.value.size)
    }

    @Test
    fun signingOutClearsEveryLayerAndNothingArrivesLate() = withScreens {
        openFromThePeopleList(ANNA)
        openFromPage(0)
        val gate = Gate()
        library.holdBack = "person=2" to gate
        layers.setInfoOpen((layers.top as ViewerLayer).id, true)
        people.openPerson(library.person(BELA))
        thread.until { pageRequestsFor(BELA) == 1 }

        people.reset()
        gate.open()
        thread.settle()

        assertTrue(layers.stack.value.isEmpty())
        assertNull(people.state.value.page)
        assertEquals("tabs", onScreen())
    }
}
