package com.gggateway.gateway

import java.io.File
import java.io.IOException
import java.io.RandomAccessFile
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.StandardCopyOption

internal const val MEBIBYTE = 1024L * 1024
internal fun File.files() = listFiles()?.filter { it.isFile }.orEmpty()
internal fun File.checkedFiles(): List<File> {
    if (!exists()) return emptyList()
    return listFiles()?.filter { it.isFile } ?: throw IOException("无法检查存储目录，请重试。")
}

internal fun atomicReplace(temp: File, destination: File) {
    try {
        Files.move(temp.toPath(), destination.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
    } catch (_: AtomicMoveNotSupportedException) {
        Files.move(temp.toPath(), destination.toPath(), StandardCopyOption.REPLACE_EXISTING)
    }
}

internal fun File.appendJsonLines(lines: Iterable<String>) {
    val buffer = java.io.ByteArrayOutputStream()
    for (line in lines) {
        buffer.write(line.toByteArray())
        buffer.write('\n'.code)
    }
    val payload = buffer.toByteArray()
    if (payload.isEmpty()) return
    RandomAccessFile(this, "rw").use { file ->
        val end = file.length()
        try {
            if (end > 0) {
                file.seek(end - 1)
                val needsNewline = file.read() != '\n'.code
                file.seek(end)
                if (needsNewline) file.write('\n'.code)
            }
            file.write(payload)
        } catch (error: IOException) {
            runCatching { file.setLength(end) }
            throw error
        }
    }
}
