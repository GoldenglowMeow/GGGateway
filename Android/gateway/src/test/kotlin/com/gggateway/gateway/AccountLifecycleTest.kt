package com.gggateway.gateway

import com.sun.net.httpserver.HttpServer
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonArray
import java.net.InetSocketAddress
import java.nio.file.Files
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertTrue

class AccountLifecycleTest {
    @Test fun stalePostLoginProbeCannotClearNewerFailure() = runBlocking {
        exerciseOverlap(refreshStarted = true, generationFailed = true)
    }

    @Test fun stalePostLoginProbeCannotDowngradeNewerTier() = runBlocking {
        exerciseOverlap(refreshStarted = true, generationFailed = false)
    }

    @Test fun loginFailureInvalidatesProbeEvenWithoutNewTier() = runBlocking {
        exerciseOverlap(refreshStarted = false, generationFailed = true)
    }

    private suspend fun exerciseOverlap(refreshStarted: Boolean, generationFailed: Boolean) {
        val root = Files.createTempDirectory("account-lifecycle").toFile()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val account = Account(signedIn = true, tier = if (refreshStarted) AccountTier.UNKNOWN else AccountTier.ULTRA)
        val config = GatewayConfig(retainLogs = false)
        val state = GatewayState(GatewayPreferences(config, listOf(account))) {}
        val logs = RuntimeLogStore(root.resolve("logs"), { config }, scope)
        val captures = RawTrafficStore(root.resolve("captures")) { config }
        val started = CompletableDeferred<Unit>()
        val release = CountDownLatch(1)
        val reads = AtomicInteger()
        val changed = AtomicBoolean()
        val modelsSawChange = AtomicBoolean()
        val executor = Executors.newCachedThreadPool()
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.executor = executor
        server.createContext("/") { exchange ->
            val (code, raw) = when (exchange.requestURI.path.substringAfterLast('/')) {
                "GetAiStudioBenefitTier" -> if (reads.incrementAndGet() == 1) {
                    started.complete(Unit)
                    check(release.await(10, TimeUnit.SECONDS))
                    200 to "[0]"
                } else {
                    exchange.responseHeaders.add("Set-Cookie", "theme=blue; Path=/")
                    200 to "[2]"
                }
                "ListModels" -> {
                    modelsSawChange.set(exchange.requestHeaders.getFirst("Cookie")?.contains("theme=blue") == true)
                    200 to "[[]]"
                }
                "GenerateContent" -> 401 to "{}"
                else -> 404 to "{}"
            }
            val body = raw.toByteArray()
            exchange.sendResponseHeaders(code, body.size.toLong())
            exchange.responseBody.use { it.write(body) }
        }
        server.start()
        val signer = object : AccountSigner {
            override suspend fun material(account: Account): SessionMaterial {
                val extra = if (changed.get()) "; theme=blue" else ""
                return SessionMaterial("SAPISID=fixture$extra", "", 0, "Offline", "fixture")
            }
            override suspend fun sign(account: Account, digest: String, reload: Boolean, promptSample: String) =
                SignedRequest("!fixture", material(account))
            override suspend fun acceptCookies(account: Account, url: String, headers: List<String>) {
                if (headers.any { it.startsWith("theme=") }) changed.set(true)
            }
        }
        val client = PlaygroundClient(state, signer, logs, captures, "http://127.0.0.1:${server.address.port}")
        val probe = scope.async { client.probeTier(account.id) }
        try {
            withTimeout(5_000) { started.await() }
            client.enable()
            if (refreshStarted) {
                client.refreshAll()
                assertTrue(modelsSawChange.get(), "catalog request must read the updated snapshot")
            }
            if (generationFailed) {
                val catalog = client.catalog()
                val spec = requireNotNull(catalog.resolve("pg-gemini-4-neon"))
                val trace = InvocationTrace(InvocationStore(root.resolve("calls")) { config }, InvocationRecord())
                val failure = assertFailsWith<GatewayFailure> {
                    client.generate(spec, JsonArray(emptyList()), catalog, trace, null) {}
                }
                assertEquals(401, failure.status)
            }
            release.countDown()
            assertEquals(AccountTier.UNKNOWN, probe.await())
            val latest = requireNotNull(state.account(account.id))
            assertEquals(AccountTier.ULTRA, latest.tier)
            assertEquals(generationFailed, latest.loginRequired)
        } finally {
            release.countDown()
            client.stop()
            scope.cancel()
            server.stop(0)
            executor.shutdownNow()
            root.deleteRecursively()
        }
    }
}
