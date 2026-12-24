package dev.gpb.app

import dev.gpb.app.net.GpbApiException
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

class RecognitionApiTest {

    private fun withServer(test: suspend ScriptedServer.() -> Unit) {
        ScriptedServer().use { server -> runBlocking { server.test() } }
    }

    @Test
    fun searchAsksForTheClosestTwoHundredAtOnce() = withServer {
        answer = { jsonAnswer("""{"items":${itemsJson(listOf("a"))},"total":1,"has_more":false,"next_offset":1,"indexed":7,"library":9}""") }

        val found = client.searchPhotos("  a dog & a ball ", kind = "video")

        assertEquals("/api/v1/photos/search?find=a%20dog%20%26%20a%20ball&kind=video&limit=200", requests.single().path)
        assertEquals("a", found.items.single().mediaKey)
        assertEquals(7, found.indexed)
        assertEquals(9, found.library)
    }

    @Test
    fun photosNameAPersonOnlyWhenOneIsAsked() = withServer {
        answer = { jsonAnswer("""{"items":[],"total":0,"has_more":false,"next_offset":0}""") }

        client.photos()
        client.photos(offset = 60, kind = "photo", person = 12)

        assertEquals("/api/v1/photos?offset=0&limit=60&kind=all", requests[0].path)
        assertEquals("/api/v1/photos?offset=60&limit=60&kind=photo&person=12", requests[1].path)
    }

    @Test
    fun hiddenPeopleAreAskedForByName() = withServer {
        answer = { jsonAnswer("""{"people":[],"suggestions":[],"scanned":0,"library":0}""") }

        client.people()
        client.people(includeHidden = true)

        assertEquals(listOf("/api/v1/people", "/api/v1/people?hidden=1"), requests.map { it.path })
    }

    @Test
    fun emptyListsArrivingAsNullAreEmptyLists() = withServer {
        answer = { jsonAnswer("""{"people":null,"suggestions":null,"scanned":3,"library":4}""") }

        val answered = client.people()

        assertTrue(answered.people.isEmpty())
        assertTrue(answered.suggestions.isEmpty())
        assertEquals(3, answered.scanned)
    }

    @Test
    fun aPatchSendsOnlyWhatChangesEvenWhenItIsEmptyOrFalse() = withServer {
        answer = { jsonAnswer("""{"id":12,"name":"","photos":1,"hidden":false}""") }

        client.patchPerson(12, name = "")
        client.patchPerson(12, hidden = false)

        assertEquals(listOf("PATCH", "PATCH"), requests.map { it.method })
        assertEquals("/api/v1/people/12", requests[0].path)
        assertEquals("""{"name":""}""", requests[0].body)
        assertEquals("""{"hidden":false}""", requests[1].body)
    }

    @Test
    fun peopleOperationsUseTheContractsPathsAndBodies() = withServer {
        answer = { seen ->
            if (seen.path.endsWith("/merge")) jsonAnswer("""{"id":1,"photos":3}""") else noContentAnswer()
        }

        assertEquals(1L, client.mergePeople(survivorId = 1, otherId = 7).id)
        client.keepPeopleApart(1, 2)
        client.removePhotosFromPerson(1, listOf("k1", "local:k2"))

        assertEquals(
            listOf(
                Seen("POST", "/api/v1/people/1/merge", """{"other":7}"""),
                Seen("POST", "/api/v1/people/keep-apart", """{"a":1,"b":2}"""),
                Seen("POST", "/api/v1/people/1/remove-photos", """{"media_keys":["k1","local:k2"]}""")
            ),
            requests.toList()
        )
    }

    @Test
    fun aRefusalWithoutContentCarriesTheStatusAndTheSentence() = withServer {
        answer = { errorAnswer(404, "no such person") }

        try {
            client.keepPeopleApart(1, 2)
            fail("Expected GpbApiException")
        } catch (e: GpbApiException) {
            assertEquals(404, e.statusCode)
            assertEquals("no such person", e.message)
        }
    }

    @Test
    fun aCoverUrlIsUsedAsGivenWithItsVersion() = withServer {
        assertTrue(client.resolveUrl("/people/12/cover?v=981").endsWith("/people/12/cover?v=981"))
    }
}
