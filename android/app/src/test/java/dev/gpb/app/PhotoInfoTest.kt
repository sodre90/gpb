package dev.gpb.app

import dev.gpb.app.net.GpbApiException
import dev.gpb.app.state.PhotoInfoLookup
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

private const val EVERYTHING = """{
    "people":[{"id":7,"name":"Anna","photos":120,"hidden":false,"cover_url":"/people/7/cover?v=31","age":4}],
    "people_state":"done",
    "description":"Two children build a sandcastle on a beach.",
    "description_state":"done",
    "weather":"sunny"
}"""

class PhotoInfoTest {

    private fun withServer(test: suspend ScriptedServer.() -> Unit) {
        ScriptedServer().use { server -> runBlocking { server.test() } }
    }

    private fun OneThread.lookup() = PhotoInfoLookup(server.client, scope, onFailure)

    private fun described(text: String) = jsonAnswer("""{"description":"$text","description_state":"done"}""")

    @Test
    fun aMediaKeyIsEscapedIntoOnePathSegment() = withServer {
        answer = { jsonAnswer("{}") }

        client.photoInfo("local:a/b c%?#")

        assertEquals("/api/v1/photos/local:a%2Fb%20c%25%3F%23/info", requests.single().path)
        assertEquals("GET", requests.single().method)
    }

    @Test
    fun theAnswerIsReadAndWhatIsUnknownInItIgnored() = withServer {
        answer = { jsonAnswer(EVERYTHING) }

        val info = client.photoInfo("k")

        assertEquals("Anna", info.peopleFound.single().name)
        assertEquals("/people/7/cover?v=31", info.peopleFound.single().coverUrl)
        assertEquals("Two children build a sandcastle on a beach.", info.descriptionFound)
        assertTrue(!info.peopleAwaited && !info.descriptionAwaited)
    }

    @Test
    fun missingAndNullFieldsMeanThereIsNothingToShow() = withServer {
        answer = { jsonAnswer("""{"people":null,"description":null,"people_state":null}""") }

        val info = client.photoInfo("k")

        assertEquals("off", info.peopleState)
        assertEquals("off", info.descriptionState)
        assertTrue(info.peopleFound.isEmpty())
        assertNull(info.descriptionFound)
        assertTrue(!info.peopleAwaited && !info.descriptionAwaited)
    }

    @Test
    fun whatIsNotLookedAtYetIsAwaited() = withServer {
        answer = { jsonAnswer("""{"people":[],"people_state":"waiting","description_state":"waiting"}""") }

        val info = client.photoInfo("k")

        assertTrue(info.peopleAwaited && info.descriptionAwaited)
    }

    @Test
    fun whatWasFoundEarlierIsShownWhateverTheState() = withServer {
        answer = { jsonAnswer("""{"people":[{"id":1}],"description":"old","description_state":"waiting"}""") }

        val info = client.photoInfo("k")

        assertEquals(1L, info.peopleFound.single().id)
        assertEquals("old", info.descriptionFound)
        assertTrue(!info.descriptionAwaited)
    }

    @Test
    fun aBlankDescriptionIsNone() = withServer {
        answer = { jsonAnswer("""{"people_state":"done","description":"  ","description_state":"done"}""") }

        assertNull(client.photoInfo("k").descriptionFound)
    }

    @Test
    fun aPhotoTheServerDoesNotKnowIsA404() = withServer {
        answer = { errorAnswer(404, "no such photo") }

        try {
            client.photoInfo("gone")
            fail("Expected GpbApiException")
        } catch (e: GpbApiException) {
            assertEquals(404, e.statusCode)
        }
    }

    @Test
    fun anAnswerIsHeldForItsOwnPhotoOnly() = onOneThread {
        server.answer = { described("a dog") }
        val lookup = lookup()

        lookup.ask("a")
        settle()

        assertEquals("a dog", lookup.state.value.about("a").info?.descriptionFound)
        assertTrue(lookup.state.value.about("b").loading)
        assertNull(lookup.state.value.about("b").info)
    }

    @Test
    fun aLateAnswerForAnotherPhotoIsDropped() = onOneThread {
        val gate = Gate()
        server.answer = { if ("/a/" in it.path) gate.then(described("a's")) else described("b's") }
        val lookup = lookup()
        lookup.ask("a")
        until { server.requests.size == 1 }

        lookup.ask("b")
        until { !lookup.state.value.loading }
        gate.open()
        settle()

        assertEquals("b", lookup.state.value.mediaKey)
        assertEquals("b's", lookup.state.value.info?.descriptionFound)
    }

    @Test
    fun askingAgainForgetsTheOldAnswerAtOnce() = onOneThread {
        server.answer = { described("nobody is named") }
        val lookup = lookup()
        lookup.ask("a")
        settle()
        server.answer = { described("Anna") }

        lookup.ask("a")

        assertTrue(lookup.state.value.loading)
        assertNull(lookup.state.value.info)
        settle()
        assertEquals("Anna", lookup.state.value.info?.descriptionFound)
        assertEquals(2, server.requests.size)
    }

    @Test
    fun nothingComesBackOnceTheDetailsAreClosed() = onOneThread {
        val gate = Gate()
        server.answer = { gate.then(described("late")) }
        val lookup = lookup()
        lookup.ask("a")
        until { server.requests.size == 1 }

        lookup.forget()
        gate.open()
        settle()

        assertNull(lookup.state.value.mediaKey)
        assertNull(lookup.state.value.info)
    }

    private fun failureLeaves(status: Int, failed: Boolean, passedOn: Int) = onOneThread {
        server.answer = { errorAnswer(status) }
        val lookup = lookup()

        lookup.ask("a")
        settle()

        assertEquals(failed, lookup.state.value.failed)
        assertNull(lookup.state.value.info)
        assertTrue(!lookup.state.value.loading)
        assertEquals(passedOn, failures.size)
        assertTrue(toasts.isEmpty())
    }

    @Test
    fun aMissingPhotoOrAnOlderServerIsSilent() = failureLeaves(404, failed = false, passedOn = 0)

    @Test
    fun anyOtherFailureIsSaidInTheDetailsOnly() = failureLeaves(500, failed = true, passedOn = 0)

    @Test
    fun anEndedSessionGoesTheAppsUsualWay() = failureLeaves(401, failed = true, passedOn = 1)
}
