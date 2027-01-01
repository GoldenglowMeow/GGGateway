package com.gggateway.gateway

import java.io.ByteArrayOutputStream
import java.io.DataOutputStream
import java.nio.BufferUnderflowException
import java.nio.ByteBuffer
import java.security.SecureRandom

object LanName {
    private val label = Regex("[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?")
    fun normalize(input: String): String? = input.trim().takeIf(label::matches)?.lowercase()
    fun generate(): String {
        val random = SecureRandom()
        val alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
        return buildString { append("gg-"); repeat(4) { append(alphabet[random.nextInt(alphabet.length)]) } }
    }
}

/** RFC 6762 single A record. No service browsing, recursion or unicast DNS lookup. */
internal class MdnsRecord(label: String, private val ip: ByteArray) {
    val hostname = "$label.local"
    private val name = byteArrayOf(label.length.toByte()) + label.toByteArray() + byteArrayOf(5) + "local".toByteArray() + byteArrayOf(0)

    init { require(ip.size == 4 && label == LanName.normalize(label)) }

    enum class Action { IGNORE, CONFLICT, MULTICAST, UNICAST, LEGACY }
    data class Result(val action: Action, val bytes: ByteArray? = null)
    private val ignore = Result(Action.IGNORE)
    private val conflict = Result(Action.CONFLICT)

    private fun encode(probe: Boolean, ttl: Int, id: Int = 0, legacyType: Int? = null): ByteArray {
        val out = ByteArrayOutputStream(128)
        DataOutputStream(out).apply {
            writeShort(id)
            writeShort(if (probe) 0 else 0x8400)
            val question = probe || legacyType != null
            writeShort(if (question) 1 else 0)
            writeShort(if (probe) 0 else 1)
            writeShort(if (probe) 1 else 0)
            writeShort(0)
            if (question) {
                write(name)
                writeShort(legacyType ?: ANY)
                writeShort(IN)
            }
            write(name)
            writeShort(A)
            writeShort(if (probe || legacyType != null) IN else IN or HIGH)
            writeInt(ttl)
            writeShort(4)
            write(ip)
        }
        return out.toByteArray()
    }

    val probe = encode(true, TTL)
    val announcement = encode(false, TTL)
    val goodbye = encode(false, 0)

    // Bound both the number of pointer hops and the expanded wire name. Do
    // not allocate a String for every unrelated service on a busy network.
    private fun ByteBuffer.matchesName(): Boolean {
        var next = -1
        var hops = 0
        var matched = true
        var expanded = 0
        while (true) {
            val size = get().toInt() and 255
            if (size >= 192) {
                val target = ((size and 63) shl 8) or (get().toInt() and 255)
                require(++hops <= 32 && target >= 12 && target < position() - 2)
                if (next < 0) next = position()
                position(target)
                continue
            }
            require(size <= 63 && expanded + size < 255)
            if (size == 0) {
                if (next >= 0) position(next)
                return matched && expanded == name.lastIndex
            }
            if (expanded >= name.lastIndex || name[expanded].toInt() != size) matched = false
            expanded++
            repeat(size) {
                val b = get().toInt()
                val lower = if (b in 65..90) b + 32 else b
                if (expanded >= name.lastIndex || lower != name[expanded].toInt()) matched = false
                expanded++
            }
        }
    }

    private fun ByteBuffer.u16() = short.toInt() and 0xffff

    fun inspect(data: ByteArray, length: Int, sourcePort: Int, ready: Boolean): Result = try {
        parse(ByteBuffer.wrap(data, 0, length), sourcePort, ready)
    } catch (_: BufferUnderflowException) {
        ignore
    } catch (_: IllegalArgumentException) {
        ignore
    }

    private fun parse(buf: ByteBuffer, sourcePort: Int, ready: Boolean): Result = with(buf) {
        val id = u16()
        val flags = u16()
        if (flags and 0x780f != 0) return ignore
        val response = flags and 0x8000 != 0
        if (response && sourcePort != PORT) return ignore
        val questions = u16()
        val answers = u16()
        val authorities = u16()
        val additional = u16()
        if (questions + answers + authorities + additional > 512) return ignore
        var query = 0
        var unicast = false
        repeat(questions) {
            val ours = matchesName()
            val type = u16()
            val klass = u16()
            if (ours && (type == ANY || type == A) && (klass and 0x7fff == IN || klass and 0x7fff == ANY)) {
                query = type
                unicast = klass and HIGH != 0
            }
        }
        if (!response && query == 0) return ignore
        var known = false
        var clash = false
        repeat(answers + authorities + additional) { i ->
            val ours = matchesName()
            val type = u16()
            val klass = u16() and 0x7fff
            val age = int.toLong() and 0xffffffffL
            val size = u16()
            val end = position() + size
            require(end <= limit())
            if (ours && klass == IN && age > 0) {
                val simultaneous = !response && !ready && sourcePort == PORT && i in answers until answers + authorities
                val claim = response && (i < answers || i >= answers + authorities)
                if (type == A && size == 4) {
                    var order = 0
                    for (part in ip) {
                        val value = get().toInt() and 255
                        if (order == 0) order = value.compareTo(part.toInt() and 255)
                    }
                    if ((claim && order != 0) || (simultaneous && order > 0)) clash = true
                    if (!response && i < answers && order == 0 && age >= TTL / 2) known = true
                } else if ((claim || simultaneous) && (type == 28 && size == 16 || type == 5)) clash = true
            }
            position(end)
        }
        when {
            clash -> conflict
            response || !ready -> ignore
            sourcePort != PORT -> Result(Action.LEGACY, encode(false, 10, id, query))
            unicast -> Result(Action.UNICAST, announcement)
            known -> ignore
            else -> Result(Action.MULTICAST, announcement)
        }
    }

    companion object {
        const val PORT = 5353
        private const val A = 1
        private const val IN = 1
        private const val ANY = 255
        private const val HIGH = 0x8000
        private const val TTL = 120
    }
}
