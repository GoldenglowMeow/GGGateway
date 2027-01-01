package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlin.test.*

class WireParityTest {
    private fun fixture(name: String) =
        checkNotNull(javaClass.getResourceAsStream("/$name.json")).bufferedReader().use { it.readText() }

    private val request = parseJson(fixture("wire-request")) as JsonObject

    private fun encode(model: CatalogModel, body: JsonObject = request, suffix: String? = null): JsonArray {
        val converted = RequestConversion.gemini(ApiProtocol.GEMINI, body, ModelSpec(model.id, model, suffix), ThoughtSignatures())
        return WireEncoder.encode(converted, model.name, model.wireCapabilities)
    }

    @Test fun liveDefaultBeatsFallbackButExplicitControlsWin() {
        val live = Catalog.parse(fixture("wire-catalog")).single()
        assertEquals("XHIGH", live.defaultThinkingLevel)
        assertEquals(6, encode(live).at(3)[16][3].integer)
        assertEquals(1, encode(live, suffix = "LOW").at(3)[16][3].integer)
        assertEquals(2, encode(CatalogModel("gemini-4-carbon")).at(3)[16][3].integer)
        assertEquals(4, encode(CatalogModel("gemini-3.5-flash-lite")).at(3)[16][3].integer)
        assertEquals(3, encode(CatalogModel("gemma-4-31b-it")).at(3)[16][3].integer)
        assertNull(encode(live.copy(thinkingLevels = emptyList())).at(3)[16][3].present)
        val budget = parseJson("""{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":8192,"includeThoughts":false}}}""") as JsonObject
        assertEquals(2, encode(live, budget).at(3)[16][3].integer)
        assertEquals(0, encode(live, budget).at(3)[16][0].integer)
        assertEquals(8192, encode(live.copy(wireCapabilities = setOf(35,52)), budget).at(3)[16][1].integer)
    }

    @Test fun commonRequestCases() {
        val catalog = Catalog.merge(emptyList())
        parseJson(fixture("request-cases")).items.forEachIndexed { index, c ->
            val raw = c["body"] as JsonObject
            val spec = checkNotNull(catalog.resolve(raw["model"].text ?: "pg-gemini-3.8-flash"))
            val protocol = if (raw.containsKey("contents")) ApiProtocol.GEMINI else ApiProtocol.OPENAI
            fun wire(): JsonArray {
                val cache = ThoughtSignatures()
                c["cachedSignatures"].fields.forEach { (id, sig) -> cache.put(spec.model.name, id, sig.text) }
                val body = RequestConversion.gemini(protocol, raw, spec, cache)
                return WireEncoder.encode(body, spec.model.name)
            }
            val label = "case $index"
            if (c["error"] != null) {
                assertEquals(c["error"].integer, assertFailsWith<GatewayFailure>(label) { wire() }.status)
                return@forEachIndexed
            }
            val encoded = wire()
            c["signatures"]?.let { expected ->
                val turns = listOfNotNull(encoded.at(5).present) + encoded.at(1).items
                assertEquals(expected.items.map { it.items.map { sig -> sig.text } },
                    turns.map { it[0].items.map { part -> part[14].text } }, label)
            }
            for (literal in c["preserve"].items) assertContains(encoded.toString(), literal.toString(), message = label)
            c["responseSchema"]?.let { assertEquals(it, encoded.at(3)[8], label) }
            c["mediaResolution"]?.let { assertEquals(it, encoded.at(3)[17], label) }
            c["thinking"]?.let { assertEquals(it, encoded.at(3)[16], label) }
            c["turns"]?.let { assertEquals(it, encoded.at(1), label) }
            c["systemTurn"]?.let { assertEquals(it, encoded.at(5), label) }
            c["functions"]?.let { expected ->
                val names = encoded.at(6).items.flatMap { it[1].items }.map { it[0].text }
                assertEquals(expected.items.map { it.text }, names, label)
            }
            c["search"].integer?.let { assertEquals(it, encoded.at(6).items.count { tool -> tool[3].present != null }, label) }
            c["level"].integer?.let { assertEquals(it, encoded.at(3)[16][3].integer, label); assertNull(encoded.at(3)[16][1].present, label) }
            c["sampling"].items.forEachIndexed { j, expected ->
                val field = encoded.at(3)[4 + j]
                assertNull(field.text, label)
                assertEquals(expected.number, field.number, label)
            }
        }
    }

    @Test fun commonUpstreamErrors() {
        val model = "gemini-4-neon"
        val policy = RetryPolicy()
        for (row in parseJson(fixture("upstream-errors")).items) {
            val failure = UpstreamFailure(assertNotNull(row["http"].integer), row["body"].toString())
            val cause = failure.retryCause(model, signing = false)
            val action = cause?.let(policy::action) ?: RetryAction.RETURN
            assertEquals(row["category"].text, cause?.label, "HTTP ${failure.status}")
            assertEquals(row["retry"].boolean, action.retry)
            assertEquals(row["switch"].boolean, action.switch)
            val cool = row["cooldown"].boolean == true
            assertEquals(cool, policy.cooldown(failure, cause, model) != null)
            assertEquals(cool && cause != RetryCause.DAILY, policy.copy(dailyCooldown = false).cooldown(failure, cause, model) != null)
        }
    }

    @Test fun commonCookieImports() {
        parseJson(fixture("cookie-import")).items.forEachIndexed { index, row ->
            val input = row["input"].text ?: row["input"].toString()
            val cookies = runCatching { CookieImport.parse(input) }.getOrNull().orEmpty()
            val applicable = AccountCookieJar.header(cookies, "https://alkalimakersuite-pa.clients6.google.com/").contains("SAPISID=mock")
            assertEquals(row["valid"].boolean, applicable, "case $index")
        }
    }

    @Test fun thinkingBudgetWireLevels() {
        // Budget -> GenerateContent level code (not the ListModels enum).
        val cases = gatewayJson.decodeFromString<Map<String, Map<Int, Int>>>(fixture("thinking-levels"))
        assertTrue(cases.isNotEmpty())
        for ((name, budgets) in cases) {
            val model = CatalogModel(name)
            val spec = ModelSpec(model.id, model)
            for ((budget, expected) in budgets) {
                for ((protocol, json) in listOf(
                    ApiProtocol.GEMINI to """{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":$budget}}}""",
                    ApiProtocol.OPENAI to """{"messages":[{"role":"user","content":"x"}],"thinking_budget":$budget}""",
                )) {
                    val body = RequestConversion.gemini(protocol, parseJson(json) as JsonObject, spec, ThoughtSignatures())
                    val config = WireEncoder.encode(body, name).at(3)[16]
                    val label = "$name $protocol budget=$budget"
                    assertNull(config[1].present, label)
                    assertEquals(expected, config[3].integer, label)
                }
            }
        }
    }

    @Test fun thinkingBudgetFallback() {
        assertEquals("XHIGH", CatalogModel.thinkingBudgetTarget("gemini-helium", 40_000))
        assertEquals("MAX", CatalogModel.thinkingBudgetTarget("gemini-helium", 40_001))
        val model = CatalogModel("gemini-future", thinkingLevels = listOf("LOW", "XHIGH"), wireCapabilities = setOf(52))
        fun checkLevel(config: String, expected: Int) {
            val body = parseJson("""{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":$config}}""") as JsonObject
            val result = encode(model, body).at(3)[16]
            assertNull(result[1].present)
            assertEquals(expected, result[3].integer)
        }
        checkLevel("""{"thinkingBudget":12000}""", 1) // Round down if HIGH is missing.
        checkLevel("""{"thinkingBudget":1,"thinkingLevel":"MAX"}""", 6)
        checkLevel("""{"thinkingBudget":32000,"thinkingLevel":"LOW"}""", 1)
    }

    @Test fun liveSamplingDefaultsAndClientOverridesReachBothProtocols() {
        val row = wire(0 to value("models/gemini-3.8-flash"), 6 to value(42000),
            7 to wireList(value("generateContent")), 8 to value(0.0), 9 to value(0.71), 10 to value(17),
            64 to wireList(value(1), value(52), value(64)))
        val live = Catalog.parse(wireList(wireList(row)).toString()).single()
        val model = gatewayJson.decodeFromString(CatalogModel.serializer(), gatewayJson.encodeToString(CatalogModel.serializer(), live))
        fun config(protocol: ApiProtocol, json: String) = WireEncoder.encode(
            RequestConversion.gemini(protocol, parseJson(json) as JsonObject, ModelSpec(model.id, model), ThoughtSignatures()),
            model.name, model.wireCapabilities,
        ).at(3)
        val native = """{"contents":[{"parts":[{"text":"x"}]}]}"""
        for (c in listOf(
            config(ApiProtocol.GEMINI, native),
            config(ApiProtocol.OPENAI, """{"messages":[{"role":"user","content":"x"}]}"""),
        )) {
            assertEquals(42000, c[3].integer)
            assertEquals(0.0, c[4].number)
            assertEquals(0.71, c[5].number)
            assertEquals(17, c[6].integer)
        }
        val custom = config(ApiProtocol.OPENAI, """{"messages":[{"role":"user","content":"x"}],"max_tokens":123,"temperature":0.3,"top_p":0,"top_k":0}""")
        assertEquals(123, custom[3].integer)
        assertEquals(0.3, custom[4].number)
        assertEquals(0.0, custom[5].number)
        assertNull(custom[6].present)
        for (name in listOf("gemini-3.8-flash", "gemini-robotics-er-2-preview", "gemma-4-31b-it", "gemini-4-carbon")) {
            val c = encode(CatalogModel(name), parseJson(native) as JsonObject).at(3)
            assertEquals(if (name.startsWith("gemma-") || name.endsWith("carbon")) 32768 else 65536, c[3].integer)
            assertEquals(1.0, c[4].number)
            assertEquals(0.95, c[5].number)
            assertEquals(64, c[6].integer)
        }
        assertNull(Catalog.merge(emptyList()).resolve("pg-gemini-3.8-flash")?.model?.continuationLimit)
    }

    @Test fun schemaRequiresJsonAndRejectsOnlyStandaloneNullTypes() {
        val model = CatalogModel("gemini-3.8-flash")
        fun config(mime: String, schema: String) = encode(model, parseJson(
            """{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"responseMimeType":"$mime","responseSchema":$schema}}"""
        ) as JsonObject).at(3)
        val unsupported = """{"type":"object","properties":{"x":{"type":"null"}}}"""
        assertNull(config("text/plain", unsupported)[8].present)
        assertEquals(400, assertFailsWith<GatewayFailure> { config("application/json", unsupported) }.status)
        val nullable = config("application/json", """{"anyOf":[{"type":"string"},{"type":"null"}]}""")[8]
        assertEquals(1, nullable[0].integer)
        assertTrue(nullable[3].boolean == true)
        val tool = parseJson("""{"contents":[{"parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":$unsupported}]}]}""") as JsonObject
        assertEquals(400, assertFailsWith<GatewayFailure> { encode(model, tool) }.status)
    }

    @Test fun maxTokensRequiresSameFrameCheckpointAndFirstRoundHasNoPadding() {
        val model = CatalogModel("gemini-4-neon", outputLimit = 65536, continuationLimit = 1048576)
        val base = wire(0 to value("models/${model.name}"), 4 to value("proof"))
        val plan = assertNotNull(OutputContinuation.create(model, base))
        assertEquals(5, plan.request(base).size)
        val extended = wire(10 to value(1), 11 to value("prior"))
        assertNull(plan.request(extended)[10].present)
        assertEquals("prior", plan.request(extended)[11].text)
        for (position in -1..1) {
            val round = OutputRound(plan, null)
            if (position == -1) round.process(GenerationChunk(checkpoint = "early"))
            round.process(GenerationChunk(finish = "MAX_TOKENS", checkpoint = "same".takeIf { position == 0 }))
            if (position == 1) round.process(GenerationChunk(checkpoint = "late"))
            assertEquals("same".takeIf { position == 0 }, round.next())
            assertEquals("MAX_TOKENS".takeUnless { position == 0 }, round.lengthFinish()?.finish)
        }
    }

    @Test fun ultraHighResolutionIsPerPartAndRequiresCapability108() {
        val model = CatalogModel("gemini-4-neon", wireCapabilities = setOf(108))
        for (level in listOf("\"MEDIA_RESOLUTION_ULTRA_HIGH\"", "4")) {
            val input = parseJson("""
                {"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"eA=="},
                "mediaResolution":{"level":$level}}]}],"generationConfig":{"mediaResolution":$level}}
            """) as JsonObject
            val wire = encode(model, input)
            assertEquals(4, wire.at(1)[0][0][0][19][0].integer)
            assertNull(wire.at(3)[17].present)
            val unsupported = encode(model.copy(wireCapabilities = emptySet()), input)
            assertNull(unsupported.at(1)[0][0][0][19].present)
        }
    }

    @Test fun requestSlotsMatchTheWebClient() {
        val wire = encode(CatalogModel("gemini-4-neon"))
        val parts = wire.at(1)[0][0]
        assertEquals("video/*", parts[0][6][0].text)
        assertNull(parts[0][5].present)
        assertEquals(2, parts[0][15][0][0].integer)
        assertEquals("print(7)", parts[1][7][1].text)
        assertEquals("7", parts[2][8][1].text)
        assertEquals(3, parts[3][19][0].integer)
        assertEquals(1, parts[4][11][3].integer)
        assertEquals(1, wire.at(13)[2].integer)
        val linked = JsonObject(request + ("previousResponseId" to requireNotNull(value("prior"))))
        assertEquals("prior", encode(CatalogModel("gemini-4-neon"), linked).at(11).text)
        assertNull(wire.at(11).present)
        assertNull(wire.at(10).present)
        val cfg = wire.at(3)
        assertNull(cfg[18].present)
        assertEquals(1, cfg[13].integer)
        assertEquals(listOf(2,1), cfg[14].items.map { it.integer })
        val schema = cfg[8]
        assertEquals(2, schema[16].items.size)
        assertNull(schema[17].present)
        assertEquals("c", schema[19][14].text)
        assertEquals("x", schema[15][2].text)
        assertEquals(true, schema[3].boolean)
        assertEquals(listOf("a"), schema[4].items.map { it.text })
    }

    @Test fun rawResponseRetainsNativeMetadata() {
        val decoded = assertNotNull(WireDecoder().decode(parseJson(fixture("wire-response"))[0][0] as JsonArray))
        val data = decoded.gemini()
        val candidate = data["candidates"][0]
        val parts = candidate["content"]["parts"]
        assertEquals("print(7)", parts[0]["executableCode"]["code"].text)
        assertEquals("7", parts[1]["codeExecutionResult"]["output"].text)
        assertEquals(true, parts[2]["functionResponse"]["willContinue"].boolean)
        assertEquals("eA==", parts[2]["functionResponse"]["parts"][0]["inlineData"]["data"].text)
        assertEquals("s", parts[3]["toolCall"]["id"].text)
        assertNull(parts[3]["functionCall"])
        assertEquals("LOW", candidate["safetyRatings"][0]["probability"].text)
        assertEquals("cc", candidate["citationMetadata"]["citationSources"][0]["license"].text)
        assertEquals(2, data["usageMetadata"]["candidatesTokensDetails"][0]["tokenCount"].integer)
        for ((code, name) in mapOf(5 to "OTHER", 6 to "LANGUAGE", 15 to "IMAGE_OTHER", 16 to "NO_IMAGE", 17 to "IMAGE_RECITATION", 18 to "MISSING_THOUGHT_SIGNATURE")) {
            assertEquals(name, WireDecoder().decode(wireList(wireList(wire(1 to value(code)))))?.finish)
        }
    }

    @Test fun embeddedSourcesUseTheirOwnTable() {
        val g = Grounding()
        fun frame(id: String) = wire(1 to wireList(wireList(wireList(value("https://$id.test")))),
            2 to wireList(wireList(wireList(value(0), value(0), value(1), value(id)), wireList(value(0)))),
            5 to wireList(value(id)))
        g.add(frame("a"))
        g.add(frame("b"))
        assertEquals(listOf(0,1), g.json()["groundingSupports"].items.map { it["groundingChunkIndices"][0].integer })
        assertEquals(listOf("a","b"), g.json()["webSearchQueries"].items.map { it.text })
    }

    @Test fun historicalToolArgumentsHaveTheSameFallbackOnAllPlatforms() {
        for ((i, row) in parseJson(fixture("tool-arguments")).items.withIndex()) {
            val recovery = ToolArgumentRecovery()
            assertEquals(row["expected"], recovery.parse(row["input"]), "arguments $i")
            when (row["outcome"].text) {
                "discarded" -> assertEquals(1, recovery.discarded, "arguments $i")
                "repaired" -> assertEquals(1, recovery.repaired, "arguments $i")
                "unchanged" -> assertEquals(0, recovery.repaired + recovery.discarded, "arguments $i")
            }
        }
    }

    @Test fun audioIsOmittedOnlyOnOpenAiAndFallbackWaitsForFinalOutput() = kotlinx.coroutines.runBlocking {
        val audio = objectOf("inlineData" to objectOf("mimeType" to value("audio/wav"), "data" to value("QUJD")))
        val image = objectOf("inlineData" to objectOf("mimeType" to value("image/png"), "data" to value("RA==")))
        val tool = objectOf("functionCall" to objectOf("name" to value("lookup"), "args" to objectOf()))
        val spec = ModelSpec("gemini-4-neon", CatalogModel("gemini-4-neon"))
        val hint = "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"
        for ((tail, expected) in listOf(
            emptyList<JsonObject>() to hint, listOf(tool) to "",
            listOf(objectOf("text" to value("ok")), image) to "ok![image](data:image/png;base64,RA==)"
        )) {
            for (stream in listOf(false, true)) {
                val out = ResponseConversion(ApiProtocol.OPENAI, spec, stream, false, false, false, ThoughtSignatures())
                val events = mutableListOf<OutputEvent>()
                out.accept(GenerationChunk(parts = listOf(audio))) { events += it }
                assertTrue(events.isEmpty())
                out.accept(GenerationChunk(parts = tail, finish = "STOP")) { events += it }
                val content = if (stream) {
                    out.finish { events += it }
                    events.joinToString("") { it.body["choices"][0]["delta"]["content"].text.orEmpty() }
                } else out.clientResponse()["choices"][0]["message"]["content"].text.orEmpty()
                assertEquals(expected, content)
                assertTrue(out.skippedAudio)
            }
        }
        val native = ResponseConversion(ApiProtocol.GEMINI, spec, false, false, false, false, ThoughtSignatures())
        native.accept(GenerationChunk(parts = listOf(audio), finish = "STOP")) {}
        assertEquals(audio, native.clientResponse()["candidates"][0]["content"]["parts"][0])
        assertFalse(native.skippedAudio)
    }
}
