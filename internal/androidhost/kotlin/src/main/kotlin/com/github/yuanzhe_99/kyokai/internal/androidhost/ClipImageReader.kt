package com.github.yuanzhe_99.kyokai.internal.androidhost

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import java.io.ByteArrayOutputStream
import java.io.InputStream
import kotlin.math.sqrt

// Match clipboard.rs, including the room for the base64 message envelope.
private const val maxSourceBytes = 32 shl 20
private const val maxSourcePixels = 64_000_000L
private const val maxPixels = 3840L * 2160
private const val maxWirePngBytes = (3 shl 20) - 64
// The v2 android.clipboard request has 60 bytes of JSON including the newline.
// Base64 must fit the 1 MiB local API line before the core can forward it.
private const val maxLocalPngBytes = ((1 shl 20) - 60) / 4 * 3
private val maxPngBytes = minOf(maxWirePngBytes, maxLocalPngBytes)
private const val maxReductions = 3

// A bounds probe can succeed on a truncated PNG. IEND always has zero
// length, type "IEND" and the fixed CRC ae426082.
private val pngEnd = byteArrayOf(0, 0, 0, 0, 73, 69, 78, 68, 0xae.toByte(), 0x42, 0x60, 0x82.toByte())

/** Reads a single bounded snapshot, even when the provider cannot seek or report a size. */
private fun readSource(input: InputStream): Pair<ByteArray, Int>? {
    var data = ByteArray(16 * 1024)
    var size = 0
    while (size < maxSourceBytes) {
        if (size == data.size) data = data.copyOf(minOf(data.size * 2, maxSourceBytes))
        val n = input.read(data, size, data.size - size)
        if (n == -1) return if (size == 0) null else data to size
        if (n !in 1..(data.size - size)) return null
        size += n
    }
    // Distinguish an exact fit from a truncated file without buffering the excess.
    return if (input.read() == -1) data to size else null
}

/** Probes and samples the same bytes. A provider can change content between opens. */
internal fun readClipboardPng(open: () -> InputStream?): ByteArray? {
    try {
        val (data, size) = open()?.use(::readSource) ?: return null
        val options = BitmapFactory.Options().apply {
            inJustDecodeBounds = true
            inScaled = false
        }
        BitmapFactory.decodeByteArray(data, 0, size, options)
        val w = options.outWidth
        val h = options.outHeight
        val pixels = w.toLong() * h
        if (w <= 0 || h <= 0 || pixels > maxSourcePixels) return null
        // The decoder identifies the format from the content, not the provider's MIME label.
        if (options.outMimeType == "image/png") {
            val end = size - pngEnd.size
            if (end < 0 || pngEnd.indices.any { data[end + it] != pngEnd[it] }) return null
            if (size <= maxPngBytes && pixels <= maxPixels) return data.copyOf(size)
        }
        // BitmapFactory rounds sample sizes down to powers of two. Round both
        // dimensions up so odd edges and narrow images also fit the pixel limit.
        var sample = 1
        while ((1L + (w - 1) / sample) * (1L + (h - 1) / sample) > maxPixels) sample *= 2
        options.inJustDecodeBounds = false
        options.inSampleSize = sample
        options.inPreferredConfig = Bitmap.Config.ARGB_8888
        val bitmap = BitmapFactory.decodeByteArray(data, 0, size, options) ?: return null
        return encodeClipboardPng(bitmap)
    } catch (_: Exception) {
        // Includes a revoked URI grant, a failed read or an unavailable decoder.
        return null
    } catch (_: OutOfMemoryError) {
        // A bounded allocation can still fail on a memory-constrained device.
        return null
    }
}

/** Counts all encoder output but stops buffering at the limit, even across a native call. */
private class PngOutput : ByteArrayOutputStream() {
    var written = 0L
        private set

    override fun write(b: ByteArray, off: Int, len: Int) {
        written += len
        if (written <= maxPngBytes) super.write(b, off, len)
    }

    override fun write(b: Int) {
        written++
        if (written <= maxPngBytes) super.write(b)
    }

    override fun reset() {
        super.reset()
        written = 0L
    }
}

/** Owns the decoded bitmap and every replacement until a complete PNG fits. */
private fun encodeClipboardPng(source: Bitmap): ByteArray? {
    var bitmap = source
    try {
        if (bitmap.width <= 0 || bitmap.height <= 0 || bitmap.width.toLong() * bitmap.height > maxPixels) return null
        val output = PngOutput()
        // PNG ignores quality. Use the measured bytes per pixel to avoid a
        // series of costly large encodes. Reduce by at least the core's 1/4.
        for (attempt in 0..maxReductions) {
            output.reset()
            if (!bitmap.compress(Bitmap.CompressFormat.PNG, 100, output)) return null
            if (output.written == 0L) return null
            if (output.written <= maxPngBytes) return output.toByteArray()
            if (attempt == maxReductions || bitmap.width == 1 && bitmap.height == 1) break
            val scale = minOf(0.75, sqrt(maxPngBytes.toDouble() / output.written))
            val width = maxOf(1, (bitmap.width * scale).toInt())
            val height = maxOf(1, (bitmap.height * scale).toInt())
            val next = Bitmap.createScaledBitmap(bitmap, width, height, true)
            if (next === bitmap) break
            bitmap.recycle()
            bitmap = next
        }
        return null
    } finally {
        bitmap.recycle()
    }
}
