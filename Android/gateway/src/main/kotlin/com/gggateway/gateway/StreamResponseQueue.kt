package com.gggateway.gateway

import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.channels.ChannelResult
import kotlinx.coroutines.selects.onTimeout
import kotlinx.coroutines.selects.select

internal class StreamBufferOverflow(
    val requestBytes: Long,
    val totalBytes: Long,
    val incomingBytes: Long,
) : GatewayFailure(503, "本地响应缓冲区已满，已中止本次请求。")

internal sealed interface StreamRead {
    data object TimedOut : StreamRead
    data object End : StreamRead
    class Failed(val error: GatewayFailure) : StreamRead
    class Frame(val event: OutputEvent, val bytes: Long) : StreamRead
}

/** One pool covers both protocols, delivery formats and listeners. */
internal class StreamBufferPool(private val totalLimit: Long = 128L * 1024 * 1024) {
    companion object {
        const val REQUEST_LIMIT = 64L * 1024 * 1024
        const val FRAME_LIMIT = 128
        val shared = StreamBufferPool()
    }

    private var total = 0L
    val currentBytes: Long get() = synchronized(this) { total }

    inner class Queue(private val requestLimit: Long = REQUEST_LIMIT) {
        private var pending = 0L
        @Volatile var overflow: StreamBufferOverflow? = null
            private set

        // A send suspended behind 128 frames also owns its bytes. Cancellation
        // releases queued and undelivered frames without waiting for a reader.
        private val frames = Channel<StreamRead.Frame>(FRAME_LIMIT, onUndeliveredElement = ::release)

        suspend fun send(event: OutputEvent) {
            val bytes = 64L + retainedJsonBytes(event.body, requestLimit)
            val failure = synchronized(this@StreamBufferPool) {
                if (bytes > requestLimit - pending || bytes > totalLimit - total) {
                    StreamBufferOverflow(pending, total, bytes).also { overflow = it }
                } else {
                    pending += bytes
                    total += bytes
                    null
                }
            }
            if (failure != null) {
                frames.cancel()
                throw failure
            }
            frames.send(StreamRead.Frame(event, bytes))
        }

        private fun release(frame: StreamRead.Frame) = synchronized(this@StreamBufferPool) {
            pending -= frame.bytes
            total -= frame.bytes
        }

        @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
        suspend fun receive(timeoutMs: Long = 0L): StreamRead {
            val next = if (timeoutMs > 0) {
                select<ChannelResult<StreamRead.Frame>?> {
                    frames.onReceiveCatching { it }
                    onTimeout(timeoutMs) { null }
                }
            } else {
                frames.receiveCatching()
            }
            val frame = next?.getOrNull()
            if (frame != null) release(frame)
            overflow?.let { return StreamRead.Failed(it) }
            if (next == null) return StreamRead.TimedOut
            return when (val error = next.exceptionOrNull()) {
                null -> frame ?: StreamRead.End
                is GatewayFailure -> StreamRead.Failed(error)
                else -> throw error
            }
        }

        // Closing after a normal end or upstream error preserves the queued prefix.
        fun close(error: GatewayFailure? = null) { frames.close(error) }
        fun cancel() { frames.cancel() }
    }
}
