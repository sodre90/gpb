package dev.gpb.app

import dev.gpb.app.state.DescriptionSearch
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DescriptionSearchTest {

    private fun matches(vararg keys: String, indexed: Int = 10, library: Int = 10): MockResponse =
        jsonAnswer("""{"items":${itemsJson(keys.toList())},"total":${keys.size},"indexed":$indexed,"library":$library}""")

    private fun OneThread.search() = DescriptionSearch(server.client, scope, toast, onFailure)

    private val DescriptionSearch.keys: List<String> get() = state.value.matches.map { it.mediaKey }

    private suspend fun OneThread.ask(search: DescriptionSearch, phrase: String) {
        search.type(phrase)
        search.submit()
        settle()
    }

    @Test
    fun nothingIsAskedBeforeAPhraseIsSubmitted() = onOneThread {
        val search = search()

        search.select(true)
        search.type("a dog")
        search.setKind("video")
        search.refresh()
        search.askAgain()
        settle()

        assertTrue(server.requests.isEmpty())
    }

    @Test
    fun aSubmittedPhraseBringsItsMatchesWithoutRepeats() = onOneThread {
        server.answer = { matches("b", "a", "b", indexed = 4, library = 9) }
        val search = search()

        ask(search, " a dog ")

        assertEquals(listOf("b", "a"), search.keys)
        assertEquals("a dog", search.state.value.phrase)
        assertEquals(4, search.state.value.indexed)
        assertEquals(9, search.state.value.library)
        assertEquals(1, server.requests.size)
    }

    @Test
    fun theKindChipsAskAboutTheSubmittedPhraseNotTheOneBeingTyped() = onOneThread {
        server.answer = { matches("a") }
        val search = search()
        ask(search, "dog")

        search.type("dog and a ca")
        search.setKind("video")
        settle()

        assertEquals("/api/v1/photos/search?find=dog&kind=video&limit=200", server.requests.last().path)
    }

    private fun aLateAnswerChangesNothing(late: () -> MockResponse) = onOneThread {
        val gate = Gate()
        server.answer = { if ("find=first" in it.path) gate.then(late()) else matches("second") }
        val search = search()
        search.type("first")
        search.submit()
        until { server.requests.size == 1 }

        search.type("then")
        search.submit()
        until { search.keys == listOf("second") }
        val shown = search.state.value
        gate.open()
        settle()

        assertEquals(shown, search.state.value)
        assertTrue(failures.isEmpty())
        assertTrue(toasts.isEmpty())
    }

    @Test
    fun aLateAnswerDoesNotReplaceANewerOne() = aLateAnswerChangesNothing { matches("first") }

    @Test
    fun aLateFailureDoesNotDisturbANewerAnswer() = aLateAnswerChangesNothing { errorAnswer(503) }

    @Test
    fun clearingDropsAnAnswerStillOnItsWay() = onOneThread {
        val gate = Gate()
        server.answer = { gate.then(matches("a")) }
        val search = search()
        search.type("dog")
        search.submit()
        until { server.requests.size == 1 }

        search.clear()
        gate.open()
        settle()

        assertTrue(search.keys.isEmpty())
        assertEquals("", search.state.value.phrase)
        assertEquals("", search.state.value.draft)
    }

    @Test
    fun searchTurnedOffReplacesTheMatchesAndSaysSo() = onOneThread {
        server.answer = { matches("a") }
        val search = search()
        ask(search, "dog")

        server.answer = { errorAnswer(409) }
        search.refresh()
        settle()

        assertTrue(search.keys.isEmpty())
        assertEquals("Search by description is turned off on the server.", search.state.value.problem)
    }

    @Test
    fun aServiceThatDoesNotAnswerIsSaidOnTheScreen() = onOneThread {
        server.answer = { errorAnswer(503) }
        val search = search()

        ask(search, "dog")

        assertEquals("The search service did not answer. Try again in a moment.", search.state.value.problem)
        assertTrue(!search.state.value.loading)
        assertTrue(toasts.isEmpty())
    }

    @Test
    fun aFailedRefreshKeepsTheMatchesAndSaysSo() = onOneThread {
        server.answer = { matches("a") }
        val search = search()
        ask(search, "dog")

        server.answer = { errorAnswer(503) }
        search.refresh()
        settle()

        assertEquals(listOf("a"), search.keys)
        assertNull(search.state.value.problem)
        assertEquals(1, toasts.size)
    }

    @Test
    fun aPullShowsAsRefreshingEvenWithNothingOnTheScreenAndKeepsWhatIsSaid() = onOneThread {
        server.answer = { errorAnswer(503) }
        val search = search()
        ask(search, "dog")
        val problem = search.state.value.problem
        val gate = Gate()
        server.answer = { gate.then(matches("a")) }

        search.refresh()

        assertTrue(search.state.value.refreshing)
        assertTrue(!search.state.value.loading)
        assertEquals(problem, search.state.value.problem)

        gate.open()
        settle()

        assertTrue(!search.state.value.refreshing)
        assertNull(search.state.value.problem)
        assertEquals(listOf("a"), search.keys)
    }

    @Test
    fun otherFailuresGoToTheAppsHandlerAndStayOnTheScreen() = onOneThread {
        server.answer = { errorAnswer(500, "disk full") }
        val search = search()

        ask(search, "dog")

        assertEquals(1, failures.size)
        assertEquals("Could not search. disk full", search.state.value.problem)
    }

    @Test
    fun photosThatLeftTheLibraryLeaveTheMatches() = onOneThread {
        server.answer = { matches("a", "b", "c") }
        val search = search()
        ask(search, "dog")

        search.forget(setOf("b"))

        assertEquals(listOf("a", "c"), search.keys)
    }
}
