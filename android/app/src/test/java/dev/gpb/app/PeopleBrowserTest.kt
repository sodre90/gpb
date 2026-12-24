package dev.gpb.app

import dev.gpb.app.data.ApiPerson
import dev.gpb.app.state.PeopleBrowser
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PeopleBrowserTest {

    private val anna = ApiPerson(id = 1, name = "Anna", photos = 100)
    private val unnamed = ApiPerson(id = 2, photos = 5)
    private val bela = ApiPerson(id = 3, name = "Bela", photos = 4)

    private fun ApiPerson.json() =
        """{"id":$id,"name":"$name","photos":$photos,"hidden":$hidden,"cover_url":"/people/$id/cover?v=1"}"""

    private fun peopleAnswer(
        vararg people: ApiPerson,
        suggestions: List<Pair<ApiPerson, ApiPerson>> = emptyList()
    ): MockResponse = jsonAnswer(
        """{"people":${people.joinToString(",", "[", "]") { it.json() }},""" +
            """"suggestions":${suggestions.joinToString(",", "[", "]") { (a, b) -> """{"a":${a.json()},"b":${b.json()}}""" }},""" +
            """"scanned":8,"library":10}"""
    )

    private fun pageAnswer(keys: List<String>, total: Int = keys.size, nextOffset: Int = keys.size): MockResponse =
        jsonAnswer(
            """{"items":${itemsJson(keys)},"total":$total,"has_more":${nextOffset < total},"next_offset":$nextOffset}"""
        )

    private fun numbered(prefix: String, count: Int) = (1..count).map { "$prefix$it" }

    private fun OneThread.browser() = PeopleBrowser(server.client, scope, toast, onFailure)

    private val PeopleBrowser.ids: List<Long> get() = state.value.people.map { it.id }

    private val PeopleBrowser.pageKeys: List<String> get() = state.value.page?.photos.orEmpty().map { it.mediaKey }

    private suspend fun OneThread.opened(browser: PeopleBrowser): PeopleBrowser {
        browser.open()
        settle()
        return browser
    }

    @Test
    fun openingShowsPeopleWithoutRepeats() = onOneThread {
        server.answer = {
            peopleAnswer(anna, unnamed, anna, suggestions = listOf(anna to unnamed, unnamed to anna))
        }

        val people = opened(browser())

        assertEquals(listOf(1L, 2L), people.ids)
        assertEquals(1, people.state.value.suggestions.size)
        assertEquals(8, people.state.value.scanned)
        assertEquals(10, people.state.value.library)
        assertTrue(people.state.value.loaded)
    }

    @Test
    fun aPersonsFirstPageDropsRepeatsAndSoDoesTheNext() = onOneThread {
        server.answer = {
            if ("offset=0" in it.path) {
                pageAnswer(listOf("a", "a", "b"), total = 5, nextOffset = 3)
            } else {
                pageAnswer(listOf("b", "c"), total = 5, nextOffset = 5)
            }
        }
        val people = browser()

        people.openPerson(anna)
        settle()
        people.loadPhotos(reset = false)
        settle()

        assertEquals(listOf("a", "b", "c"), people.pageKeys)
        assertEquals("/api/v1/photos?offset=3&limit=60&kind=all&person=1", server.requests.last().path)
    }

    private fun anotherPersonsLateAnswerChangesNothing(late: () -> MockResponse) = onOneThread {
        val gate = Gate()
        server.answer = { if ("person=1" in it.path) gate.then(late()) else pageAnswer(listOf("belas")) }
        val people = browser()
        people.openPerson(anna)
        until { server.requests.size == 1 }

        people.openPerson(bela)
        until { people.pageKeys == listOf("belas") }
        val shown = people.state.value
        gate.open()
        settle()

        assertEquals(shown, people.state.value)
        assertTrue(failures.isEmpty())
        assertTrue(toasts.isEmpty())
    }

    @Test
    fun anotherPersonsLateAnswerDoesNotAppear() =
        anotherPersonsLateAnswerChangesNothing { pageAnswer(listOf("annas")) }

    @Test
    fun anotherPersonsLateDisappearanceDoesNotCloseThisPage() =
        anotherPersonsLateAnswerChangesNothing { errorAnswer(404) }

    private fun aLateAnswerForAnotherKindChangesNothing(late: () -> MockResponse) = onOneThread {
        val gate = Gate()
        server.answer = { if ("kind=all" in it.path) gate.then(late()) else pageAnswer(listOf("video")) }
        val people = browser()
        people.openPerson(anna)
        until { server.requests.size == 1 }

        people.setKind("video")
        until { people.pageKeys == listOf("video") }
        val shown = people.state.value
        gate.open()
        settle()

        assertEquals(shown, people.state.value)
        assertTrue(failures.isEmpty())
    }

    @Test
    fun aLateAnswerForAnotherKindDoesNotAppear() =
        aLateAnswerForAnotherKindChangesNothing { pageAnswer(listOf("everything")) }

    @Test
    fun aLateFailureForAnotherKindSaysNothing() =
        aLateAnswerForAnotherKindChangesNothing { errorAnswer(500) }

    private fun anOlderListChangesNothing(late: () -> MockResponse) = onOneThread {
        val gate = Gate()
        var lists = 0
        server.answer = { if (++lists == 1) gate.then(late()) else peopleAnswer(bela) }
        val people = browser()
        people.reload()
        until { lists == 1 }

        people.reload()
        until { people.ids == listOf(3L) }
        val shown = people.state.value
        gate.open()
        settle()

        assertEquals(shown, people.state.value)
        assertTrue(failures.isEmpty())
    }

    @Test
    fun anOlderListArrivingLateIsDropped() = anOlderListChangesNothing { peopleAnswer(anna) }

    @Test
    fun anOlderListFailingLateSaysNothing() = anOlderListChangesNothing { errorAnswer(500) }

    @Test
    fun aListAskedForBeforeAMergeCannotBringTheMergedPersonBack() = onOneThread {
        server.answer = { peopleAnswer(anna, unnamed) }
        val people = opened(browser())
        val gate = Gate()
        var lists = 0
        server.answer = {
            when {
                it.method == "POST" -> jsonAnswer(anna.copy(photos = 105).json())
                ++lists == 1 -> gate.then(peopleAnswer(anna, unnamed))
                else -> peopleAnswer(anna.copy(photos = 105))
            }
        }
        people.reload()
        until { lists == 1 }

        people.merge(survivorId = 1, otherId = 2)
        until { lists == 2 && !people.state.value.loading }
        gate.open()
        settle()

        assertEquals(listOf(1L), people.ids)
        assertEquals(105, people.state.value.people.single().photos)
    }

    @Test
    fun aMergeIsShownEvenWhenTheFreshListDoesNotArrive() = onOneThread {
        server.answer = { peopleAnswer(anna, unnamed, bela, suggestions = listOf(anna to unnamed, bela to anna)) }
        val people = opened(browser())
        server.answer = {
            if (it.method == "POST") jsonAnswer(anna.copy(photos = 105).json()) else errorAnswer(500)
        }

        people.merge(survivorId = 1, otherId = 2)
        settle()

        assertEquals(listOf(1L, 3L), people.ids)
        assertTrue(people.state.value.suggestions.isEmpty())
    }

    @Test
    fun mergingFromAPersonsPageMovesThePageToWhoeverStays() = onOneThread {
        server.answer = {
            when {
                it.method == "POST" -> jsonAnswer(anna.json())
                "person=2" in it.path -> pageAnswer(listOf("u"))
                "person=1" in it.path -> pageAnswer(listOf("u", "a"))
                else -> peopleAnswer(anna, unnamed)
            }
        }
        val people = opened(browser())
        people.openPerson(unnamed)
        settle()

        people.merge(survivorId = 1, otherId = 2)
        settle()

        assertEquals(1L, people.state.value.page?.person?.id)
        assertEquals(listOf("u", "a"), people.pageKeys)
        assertTrue(server.requests.any { it == Seen("POST", "/api/v1/people/1/merge", """{"other":2}""") })
    }

    @Test
    fun aFailedChangeLeavesEverythingAsItWasAndSaysSo() = onOneThread {
        server.answer = {
            if ("person=1" in it.path) pageAnswer(listOf("a", "b")) else peopleAnswer(anna, unnamed, suggestions = listOf(anna to unnamed))
        }
        val people = opened(browser())
        people.openPerson(anna)
        settle()
        val before = people.state.value
        server.answer = { errorAnswer(500, "disk full") }

        people.rename(1, "Annie")
        settle()
        people.setHidden(1, true)
        settle()
        people.merge(survivorId = 2, otherId = 1)
        settle()
        people.keepApart(before.suggestions.single())
        settle()
        people.removeFromPerson(1, setOf("a"))
        settle()

        assertEquals(before, people.state.value)
        assertEquals(5, failures.size)
    }

    @Test
    fun onlyOneChangeRunsAtATime() = onOneThread {
        val gate = Gate()
        server.answer = { if (it.method == "PATCH") gate.then(jsonAnswer(anna.json())) else peopleAnswer(anna) }
        val people = browser()

        people.rename(1, "Anna")
        people.rename(1, "Anna")
        gate.open()
        settle()

        assertEquals(1, server.requests.count { it.method == "PATCH" })
    }

    @Test
    fun renamingUpdatesTheListThePageAndTheSuggestions() = onOneThread {
        server.answer = {
            when {
                it.method == "PATCH" -> jsonAnswer(unnamed.copy(name = "Cili").json())
                "person=2" in it.path -> pageAnswer(listOf("u"))
                server.requests.any { seen -> seen.method == "PATCH" } -> errorAnswer(500)
                else -> peopleAnswer(anna, unnamed, suggestions = listOf(anna to unnamed))
            }
        }
        val people = opened(browser())
        people.openPerson(unnamed)
        settle()

        people.rename(2, "  Cili ")
        settle()

        assertEquals("""{"name":"Cili"}""", server.requests.single { it.method == "PATCH" }.body)
        assertEquals("Cili", people.state.value.people.last().name)
        assertEquals("Cili", people.state.value.page?.person?.name)
        assertEquals("Cili", people.state.value.suggestions.single().b.name)
    }

    @Test
    fun aHiddenPersonLeavesTheGridAndTheSuggestions() = onOneThread {
        server.answer = {
            when {
                it.method == "PATCH" -> jsonAnswer(unnamed.copy(hidden = true).json())
                server.requests.any { seen -> seen.method == "PATCH" } -> errorAnswer(500)
                else -> peopleAnswer(anna, unnamed, suggestions = listOf(anna to unnamed))
            }
        }
        val people = opened(browser())

        people.setHidden(2, true)
        settle()

        assertEquals(listOf(anna.id), people.state.value.shownPeople.map { it.id })
        assertTrue(people.state.value.suggestions.isEmpty())
    }

    @Test
    fun showingHiddenPeopleAsksForThem() = onOneThread {
        server.answer = { peopleAnswer(anna, unnamed.copy(hidden = true)) }
        val people = opened(browser())
        assertEquals(1, people.state.value.shownPeople.size)

        people.setShowHidden(true)
        settle()

        assertEquals("/api/v1/people?hidden=1", server.requests.last().path)
        assertEquals(2, people.state.value.shownPeople.size)
    }

    @Test
    fun sayingTheyAreDifferentDropsOnlyThatSuggestion() = onOneThread {
        server.answer = { peopleAnswer(anna, unnamed, bela, suggestions = listOf(anna to unnamed, anna to bela)) }
        val people = opened(browser())
        server.answer = { if (it.method == "POST") noContentAnswer() else errorAnswer(500) }

        people.keepApart(people.state.value.suggestions.first())
        settle()

        assertEquals(listOf("1-3"), people.state.value.suggestions.map { it.key })
    }

    @Test
    fun takingPhotosOutMovesTheNextPageBackByAsMany() = onOneThread {
        server.answer = {
            when {
                it.method == "POST" -> noContentAnswer()
                "offset=0" in it.path -> pageAnswer(numbered("p", 60), total = 100, nextOffset = 60)
                "offset=58" in it.path -> pageAnswer(numbered("q", 42), total = 98, nextOffset = 100)
                else -> peopleAnswer(anna.copy(photos = 98))
            }
        }
        val people = browser()
        people.openPerson(anna)
        settle()

        people.removeFromPerson(1, setOf("p1", "p2"))
        settle()

        assertEquals(58, people.pageKeys.size)
        assertEquals(98, people.state.value.page?.total)
        assertEquals(58, people.state.value.page?.nextOffset)
        assertEquals(98, people.state.value.page?.person?.photos)

        people.loadPhotos(reset = false)
        settle()

        assertEquals(100, people.pageKeys.size)
    }

    @Test
    fun aNextPageOnItsWayIsDroppedWhenPhotosAreTakenOut() = onOneThread {
        val gate = Gate()
        server.answer = {
            when {
                it.method == "POST" -> noContentAnswer()
                "offset=0" in it.path -> pageAnswer(listOf("a", "b"), total = 4, nextOffset = 2)
                "offset=2" in it.path -> gate.then(pageAnswer(listOf("late"), total = 4, nextOffset = 4))
                else -> peopleAnswer(anna.copy(photos = 99))
            }
        }
        val people = browser()
        people.openPerson(anna)
        settle()
        people.loadPhotos(reset = false)
        until { server.requests.size == 2 }

        people.removeFromPerson(1, setOf("a"))
        until { !people.state.value.changing }
        gate.open()
        settle()

        assertEquals(listOf("b"), people.pageKeys)
        assertEquals(1, people.state.value.page?.nextOffset)
        assertTrue(!people.state.value.page!!.loadingMore)
    }

    @Test
    fun takingOutEverythingLoadedAsksForWhatIsLeft() = onOneThread {
        var removed = false
        server.answer = {
            when {
                it.method == "POST" -> noContentAnswer().also { removed = true }
                "person=1" in it.path -> if (removed) pageAnswer(listOf("c")) else pageAnswer(listOf("a", "b"), total = 3)
                else -> peopleAnswer(anna)
            }
        }
        val people = browser()
        people.openPerson(anna)
        settle()

        people.removeFromPerson(1, setOf("a", "b"))
        settle()

        assertEquals(listOf("c"), people.pageKeys)
    }

    @Test
    fun pullingAFailedPageDoesNotClaimThereIsNothingBeforeTheAnswer() = onOneThread {
        server.answer = { errorAnswer(500) }
        val people = browser()
        people.openPerson(anna)
        settle()
        val gate = Gate()
        server.answer = { gate.then(pageAnswer(listOf("a"))) }

        people.loadPhotos(reset = true, pullToRefresh = true)

        assertTrue(people.state.value.page!!.refreshing)
        assertTrue(people.state.value.page!!.failed)

        gate.open()
        settle()

        assertTrue(!people.state.value.page!!.failed)
        assertEquals(listOf("a"), people.pageKeys)
    }

    @Test
    fun aPersonWhoIsGoneClosesTheirPage() = onOneThread {
        server.answer = { if ("person=" in it.path) errorAnswer(404) else peopleAnswer(bela) }
        val people = opened(browser())

        people.openPerson(anna)
        settle()

        assertNull(people.state.value.page)
        assertEquals(listOf("That person is no longer there."), toasts)
        assertTrue(failures.isEmpty())
        assertEquals(listOf(3L), people.ids)
    }

    @Test
    fun aMoveOutOfTheLibraryReloadsWhatIsOpen() = onOneThread {
        server.answer = { if ("person=" in it.path) pageAnswer(listOf("a")) else peopleAnswer(anna) }
        val people = opened(browser())
        people.openPerson(anna)
        settle()
        val before = server.requests.size

        people.libraryChanged()
        settle()

        assertEquals(before + 2, server.requests.size)
    }

    @Test
    fun aMoveOutOfTheLibraryForgetsTheListOfAClosedScreen() = onOneThread {
        server.answer = { peopleAnswer(anna, bela, suggestions = listOf(anna to bela)) }
        val people = opened(browser())
        people.close()
        val before = server.requests.size

        people.libraryChanged()
        settle()

        assertTrue(people.ids.isEmpty())
        assertTrue(people.state.value.suggestions.isEmpty())
        assertTrue(!people.state.value.loaded)
        assertEquals(before, server.requests.size)
    }

    @Test
    fun aCopyTheServerTookOutTooLeavesThePage() = onOneThread {
        var removed = false
        server.answer = {
            when {
                it.method == "POST" -> noContentAnswer().also { removed = true }
                "person=" in it.path -> pageAnswer(if (removed) listOf("c", "d") else listOf("a", "a-copy", "c", "d"))
                else -> peopleAnswer(bela.copy(photos = if (removed) 2 else 4))
            }
        }
        val people = opened(browser())
        people.openPerson(bela)
        settle()

        people.removeFromPerson(3, setOf("a"))
        settle()

        assertEquals(listOf("c", "d"), people.pageKeys)
    }

    @Test
    fun aPersonLeftWithNothingButTheCopyClosesTheirPage() = onOneThread {
        var removed = false
        server.answer = {
            when {
                it.method == "POST" -> noContentAnswer().also { removed = true }
                "person=" in it.path -> if (removed) errorAnswer(404) else pageAnswer(listOf("a", "a-copy"))
                else -> if (removed) peopleAnswer(anna) else peopleAnswer(anna, bela.copy(photos = 2))
            }
        }
        val people = opened(browser())
        people.openPerson(bela.copy(photos = 2))
        settle()

        people.removeFromPerson(3, setOf("a"))
        settle()

        assertNull(people.state.value.page)
    }

    @Test
    fun signingOutLeavesNothingBehindNotEvenALateAnswer() = onOneThread {
        val gate = Gate()
        server.answer = { gate.then(peopleAnswer(anna)) }
        val people = browser()
        people.open()
        until { server.requests.size == 1 }

        people.reset()
        gate.open()
        settle()

        assertTrue(people.ids.isEmpty())
        assertTrue(!people.state.value.open)
    }
}
