package com.gggateway.gateway

import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonPrimitive
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertIs
import kotlin.test.assertNull
import kotlin.test.assertSame
import kotlin.test.assertTrue

class StreamResponseQueueTest {
    private val tiny = OutputEvent(JsonPrimitive("a"))
    private val tinyBytes = 98L

    @Test fun permits128FramesThenBackpressuresAndPreservesOrder() = runBlocking {
        val pool = StreamBufferPool()
        val queue = pool.Queue()
        val producer = launch(start = CoroutineStart.UNDISPATCHED) {
            for (i in 0..128) queue.send(OutputEvent(JsonPrimitive(i)))
            queue.close()
        }
        assertFalse(producer.isCompleted)
        assertNull(queue.overflow)
        withTimeout(3_000) {
            for (i in 0..128) {
                val frame = assertIs<StreamRead.Frame>(queue.receive())
                assertEquals(JsonPrimitive(i), frame.event.body)
            }
            assertSame(StreamRead.End, queue.receive())
            producer.join()
        }
        assertEquals(0L, pool.currentBytes)
    }

    @Test fun perRequestAndSharedLimitsReleaseBeforeSlowConsumersResume() = runBlocking {
        val pool = StreamBufferPool()
        val a = pool.Queue()
        val b = pool.Queue()
        // 512 KiB per retained frame. Reusing the fixture avoids a 128 MiB test allocation.
        val large = OutputEvent(JsonPrimitive("x".repeat((512 * 1024 - 96) / 2)))
        repeat(128) {
            a.send(large)
            b.send(large)
        }
        assertEquals(128L shl 20, pool.currentBytes)
        val global = assertFailsWith<StreamBufferOverflow> { pool.Queue().send(tiny) }
        assertEquals(0L, global.requestBytes)
        assertEquals(128L shl 20, global.totalBytes)
        val first = assertFailsWith<StreamBufferOverflow> { a.send(tiny) }
        assertEquals(64L shl 20, first.requestBytes)
        assertEquals(64L shl 20, pool.currentBytes)
        // The global pool still has space, so B now independently hits its request limit.
        val second = assertFailsWith<StreamBufferOverflow> { b.send(tiny) }
        assertEquals(64L shl 20, second.totalBytes)
        assertEquals(0L, pool.currentBytes)
        val next = pool.Queue()
        next.send(tiny)
        assertSame(first, assertIs<StreamRead.Failed>(a.receive()).error)
        assertSame(second, assertIs<StreamRead.Failed>(b.receive()).error)
        a.cancel()
        b.cancel()
        assertEquals(tinyBytes, pool.currentBytes)
        assertSame(tiny, assertIs<StreamRead.Frame>(next.receive()).event)
        assertEquals(0L, pool.currentBytes)
    }

    @Test fun normalErrorsDrainInOrderAndTimeoutDoesNotLoseNextEvent() = runBlocking {
        val pool = StreamBufferPool()
        val queue = pool.Queue()
        assertSame(StreamRead.TimedOut, queue.receive(5))
        queue.send(tiny)
        val failure = GatewayFailure(502, "upstream")
        queue.close(failure)
        assertSame(tiny, assertIs<StreamRead.Frame>(queue.receive(50)).event)
        assertSame(failure, assertIs<StreamRead.Failed>(queue.receive()).error)
        assertEquals(0L, pool.currentBytes)
    }

    @Test fun cancellingFullQueueReleasesBufferedAndSuspendedSendExactlyOnce() = runBlocking {
        val pool = StreamBufferPool()
        repeat(2) { cancelSenderFirst ->
            val queue = pool.Queue()
            repeat(128) { queue.send(tiny) }
            val sender = launch(start = CoroutineStart.UNDISPATCHED) { queue.send(tiny) }
            assertFalse(sender.isCompleted)
            assertEquals(129L * tinyBytes, pool.currentBytes)
            if (cancelSenderFirst == 1) sender.cancelAndJoin()
            queue.cancel()
            sender.join()
            assertEquals(0L, pool.currentBytes)
            queue.cancel()
            assertEquals(0L, pool.currentBytes)
        }
    }

    @Test fun longStreamsOnlyChargeOutstandingFrames() = runBlocking {
        val pool = StreamBufferPool(tinyBytes)
        val queue = pool.Queue(tinyBytes)
        repeat(4096) {
            queue.send(tiny)
            assertSame(tiny, assertIs<StreamRead.Frame>(queue.receive()).event)
        }
        assertNull(queue.overflow)
        assertEquals(0L, pool.currentBytes)
    }

    @Test fun concurrentPressureNeverExceedsSharedLimitAndAllReservationsReturn() = runBlocking {
        val pool = StreamBufferPool(31 * tinyBytes)
        withTimeout(10_000) {
            List(24) {
                async(Dispatchers.Default) {
                    repeat(100) {
                        val queue = pool.Queue()
                        try {
                            repeat(8) {
                                queue.send(tiny)
                                assertTrue(pool.currentBytes in tinyBytes..(31 * tinyBytes))
                            }
                            queue.receive()
                        } catch (_: StreamBufferOverflow) {
                            assertTrue(queue.overflow != null)
                        } finally {
                            queue.cancel()
                        }
                    }
                }
            }.awaitAll()
        }
        assertEquals(0L, pool.currentBytes)
    }
}
