package dev.gpb.app

import dev.gpb.app.data.InMemoryPinStore
import dev.gpb.app.net.GpbApiClient
import dev.gpb.app.net.TofuTrustManager
import dev.gpb.app.state.FailureHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertTrue
import java.io.Closeable
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

data class Seen(val method: String, val path: String, val body: String)

/** A real HTTP server answering as a test says, and the app's own client pointed at it. */
class ScriptedServer : Closeable {
    private val web = MockWebServer()
    val requests = CopyOnWriteArrayList<Seen>()
    val authHeaders = CopyOnWriteArrayList<String>()

    @Volatile
    var answer: (Seen) -> MockResponse = { MockResponse().setResponseCode(500) }

    init {
        web.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val seen = Seen(request.method.orEmpty(), request.path.orEmpty(), request.body.readUtf8())
                requests += seen
                authHeaders += request.getHeader("Authorization").orEmpty()
                return answer(seen)
            }
        }
        web.start()
    }

    val client = GpbApiClient(
        trustManager = TofuTrustManager(InMemoryPinStore()),
        tokenProvider = { "session-token" },
        baseUrlProvider = { web.url("/").toString() }
    )

    override fun close() = web.shutdown()
}

fun jsonAnswer(body: String): MockResponse =
    MockResponse().setHeader("Content-Type", "application/json").setBody(body)

fun errorAnswer(status: Int, sentence: String = "no"): MockResponse =
    jsonAnswer("""{"error":"$sentence"}""").setResponseCode(status)

fun noContentAnswer(): MockResponse = MockResponse().setResponseCode(204)

fun itemsJson(keys: List<String>): String =
    keys.joinToString(",", "[", "]") { """{"media_key":"$it","thumb_url":"/thumb/$it"}""" }

/** Holds an answer back until the test lets it go, to make a request arrive late on purpose. */
class Gate {
    private val latch = CountDownLatch(1)

    fun open() = latch.countDown()

    fun then(response: MockResponse): MockResponse {
        assertTrue("the gate was never opened", latch.await(5, TimeUnit.SECONDS))
        return response
    }
}

/**
 * Runs a test the way the app runs its state classes: every call and every answer on one thread,
 * here the test's own.
 */
class OneThread(val server: ScriptedServer, private val work: kotlinx.coroutines.Job, val scope: CoroutineScope) {
    val toasts = mutableListOf<String>()
    val failures = mutableListOf<Throwable>()
    val toast: (String) -> Unit = { toasts += it }
    val onFailure: FailureHandler = { error, _, _ -> failures += error }

    suspend fun until(condition: () -> Boolean) {
        while (!condition()) delay(5)
    }

    suspend fun settle() {
        while (work.children.any()) work.children.toList().joinAll()
    }
}

fun onOneThread(test: suspend OneThread.() -> Unit) {
    ScriptedServer().use { server ->
        runBlocking {
            val work = SupervisorJob()
            val scope = CoroutineScope(coroutineContext + work)
            try {
                withTimeout(15_000) { OneThread(server, work, scope).test() }
            } finally {
                work.cancel()
            }
        }
    }
}
