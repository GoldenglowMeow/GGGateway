package com.gggateway.gateway

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import java.net.InetSocketAddress
import java.net.Proxy
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.nio.file.Files
import java.util.concurrent.TimeUnit
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class UpstreamDiagnosticsTest {
    @Test fun loginPresenceUsesOnlyFixedNamesAndSeparatesConcurrentSessions() {
        val history = LoginDiagnostics()
        fun begin(value: String, id: String = "a", revision: String = "r", endpoint: String = "GenerateContent") =
            history.begin(id, revision, endpoint, request.newBuilder()
                .header("Cookie", value).header("Authorization", "private-auth")
                .header("x-goog-authuser", "private-index").build())
        val complete = "SID=x; HSID=x; SSID=x; __Secure-1PSID=x; __Secure-3PSID=x; " +
            "SAPISID=x; __Secure-1PAPISID=x; __Secure-3PAPISID=x"
        val partial = "SID=; SIDCC=x; private-name=private-value; SAPISID=a=b"
        assertTrue(begin(complete)(200)!!.contains("八项齐全"))
        assertEquals(null, begin(complete)(200))
        val inFlight = begin(partial)
        begin(partial)(200)
        val summary = inFlight(401)!!
        assertTrue("上次成功[八项齐全" in summary && "本次发出[缺 SID,__Secure-1PSID,__Secure-3PSID" in summary)
        assertFalse("private" in summary || "a=b" in summary)
        assertTrue("缺 SID" in begin(partial)(401)!!)
        assertTrue(begin(partial)(200) != null)
        assertTrue("无记录" in begin(partial, id = "b")(401)!!)
        assertTrue("无记录" in begin(partial, revision = "r2")(401)!!)
        assertTrue("无记录" in begin(partial, endpoint = "ListModels")(401)!!)
    }

    @Test fun loginLogIncludesOnlyKnownResponseNamesAndErrorCategories() = runBlocking {
        val dir = Files.createTempDirectory("gateway-login-trace").toFile()
        val job = Job()
        try {
            val logs = RuntimeLogStore(dir, { GatewayConfig(retainLogs = false) }, CoroutineScope(coroutineContext + job))
            val trace = UpstreamDiagnostics(logs, "F86D4A-user", "request-01")
            val sent = request.newBuilder().header("Cookie", "SID=private-value; ignored=private-token")
                .header("Authorization", "private-auth").header("X-Goog-AuthUser", "2").build()
            val headers = okhttp3.Headers.Builder().add("Set-Cookie", "SID=private-new; Path=/")
                .add("Set-Cookie", "private-name=x").build()
            trace.loginRequest("GetAiStudioBenefitTier", sent, UpstreamTimings())(
                401, headers, "Request is missing required authentication credential. private-text", null)
            val line = logs.latest.value.single().message
            assertTrue("GetAiStudioBenefitTier 401" in line && "user=2" in line && "类型=missing" in line)
            assertTrue("响应涉及[SID]" in line)
            assertFalse("private" in line || "ignored" in line)
            assertEquals("invalid", loginFailureKind("Request had invalid authentication credentials"))
            assertEquals("other", loginFailureKind("private"))
        } finally {
            job.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    private val request = Request.Builder().url("https://example.invalid/?key=private-value").build()
    private val call = OkHttpClient().newCall(request)
    private val address = InetSocketAddress.createUnresolved("example.invalid", 443)

    @Test fun distinguishesLongHeaderWaitFromSessionAndBodyRead() {
        var time = 0L
        val timing = UpstreamTimings(now = { time })
        timing.generation(1, 1, refresh = false, signing = true)
        time += 26
        timing.checkingTier()
        time += 4
        timing.preparing()
        time += 2
        timing.readingSession()
        time += 10
        timing.preparing()
        time += 3
        timing.callStart(call)
        time += 12
        timing.requestHeadersStart(call)
        time += 23
        timing.requestBodyEnd(call, 123)
        time += 452_000
        timing.responseHeadersEnd(call, Response.Builder().request(request).protocol(Protocol.HTTP_2).code(200).message("OK").build())
        time += 14
        timing.readingBody()
        time += 510
        timing.responseBodyStart(call)
        time += 39
        val result = timing.summary().split(' ')
        for (field in listOf("attempt=1", "round=1", "refresh=false", "signMs=26", "tierMs=4",
            "prepareMs=5", "sessionMs=10", "dispatchMs=12", "sendMs=23", "waitMs=452000",
            "beforeReadMs=14", "firstReadMs=510", "receiveMs=563", "taskMs=452643")) {
            assertTrue(field in result, result.toString())
        }
    }

    @Test fun timingUsesObservedMilestonesOnly() {
        var time = 0L
        val trace = UpstreamTimings(now = { time })
        val error = SocketTimeoutException("timeout private-value")
        fun status() = trace.failure("ListModels", error)
        assertTrue("阶段未知" in status())
        trace.dnsStart(call, "example.invalid")
        time += 27
        assertTrue("DNS 解析" in status())
        trace.dnsEnd(call, "example.invalid", emptyList())
        trace.connectStart(call, address, Proxy.NO_PROXY)
        time += 55
        assertTrue("建立 TCP 连接" in status())
        trace.secureConnectStart(call)
        time += 108
        assertTrue("TLS 握手" in status())
        trace.secureConnectEnd(call, null)
        trace.connectEnd(call, address, Proxy.NO_PROXY, Protocol.HTTP_2)
        trace.requestHeadersStart(call)
        time += 8
        assertTrue("发送请求" in status())
        trace.requestHeadersEnd(call, request)
        time += 600
        assertTrue("等待上游响应头" in status())
        val response = Response.Builder().request(request).protocol(Protocol.HTTP_2).code(200).message("OK").build()
        trace.responseHeadersEnd(call, response)
        time += 302
        val result = status()
        for (text in listOf("上游传输超时", "接收上游响应", "endpoint=ListModels", "proto=h2", "taskMs=1100",
            "dnsMs=27", "connectMs=55", "tlsMs=108", "sendMs=8", "waitMs=600", "receiveMs=302")) {
            assertTrue(text in result, result)
        }
        assertFalse("private-value" in result || "example.invalid" in result)
    }

    @Test fun waaDnsFailureHasRequestAndAccountWithoutSensitiveText() = runBlocking {
        val dir = Files.createTempDirectory("gateway-network-trace").toFile()
        val job = Job()
        val scope = CoroutineScope(coroutineContext + job)
        try {
            val logs = RuntimeLogStore(dir, { GatewayConfig(retainLogs = false) }, scope)
            val client = OkHttpClient.Builder().proxy(Proxy.NO_PROXY).retryOnConnectionFailure(false)
                .dns(object : okhttp3.Dns {
                    override fun lookup(hostname: String): List<java.net.InetAddress> =
                        throw UnknownHostException("private-value")
                }).callTimeout(5, TimeUnit.SECONDS).build()
            val waa = WaaNetworkClient(client, pageOrigin = "https://example.invalid")
            val cookies = object : WaaCookieBridge {
                override suspend fun cookiesFor(url: String): String = "SID=private-value"
                override suspend fun acceptSetCookies(url: String, headers: List<String>) {}
            }
            val trace = UpstreamDiagnostics(logs, "F86D4A-user", "request-01")
            assertFailsWith<UnknownHostException> {
                withContext(trace) { waa.fetchPageMetadata(0, "offline-test", cookies) }
            }
            val entry = logs.latest.value.single { it.category == "UpstreamNet" }
            for (field in listOf("[F86D4A]", "[request-01]", "DNS 解析", "AIStudioPage", "dnsMs=", "taskMs=")) {
                assertTrue(field in entry.message, entry.message)
            }
            assertFalse("private-value" in entry.message || "example.invalid" in entry.message)
            client.dispatcher.executorService.shutdown()
        } finally {
            job.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test fun scriptFailuresUseOnlyKnownKindsAndNumericPositions() {
        assertTrue("脚本回调" in ScriptDiagnostics.describe("initTimeout", "", 0, 0))
        assertTrue("脚本回调" in ScriptDiagnostics.describe("signTimeout", "", 0, 0))
        assertEquals("JavaScript 异常 TypeError，第 8 行第 21 列",
            ScriptDiagnostics.describe("exception","TypeError",8,21))
        assertEquals("JavaScript 异常", ScriptDiagnostics.describe("secret-key","secret-token",0,12))
    }

    @Test fun outerTimeoutIncludesTheLastActivePhase() = runBlocking {
        val dir = Files.createTempDirectory("gateway-outer-trace").toFile()
        val job = Job()
        try {
            val logs = RuntimeLogStore(dir, { GatewayConfig(retainLogs = false) }, CoroutineScope(coroutineContext + job))
            val trace = UpstreamDiagnostics(logs, "F86D4A")
            val timing = UpstreamTimings()
            trace.begin("GetLoggingContext",timing)
            timing.secureConnectStart(call)
            trace.timeout("WAA 签名总等待超时",45000,"background")
            val log = logs.latest.value.last().message
            assertTrue("GetLoggingContext" in log && "TLS 握手" in log && "elapsedMs=45000" in log)
            trace.step("WAA 续签快照计算")
            trace.timeout("WAA 续签快照等待超时",15000,"active")
            assertFalse("TLS" in logs.latest.value.last().message)
        } finally {
            job.cancelAndJoin()
            dir.deleteRecursively()
        }
    }
}
