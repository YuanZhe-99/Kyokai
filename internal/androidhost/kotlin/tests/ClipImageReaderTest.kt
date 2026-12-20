// Standalone headless JVM test. Compile only with ClipImageReader.kt. These
// ImageIO stand-ins live outside Android's source sets and never use a clipboard.
package android.graphics

import com.github.yuanzhe_99.kyokai.internal.androidhost.readClipboardPng
import java.awt.image.BufferedImage
import java.awt.image.DataBufferInt
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.util.Base64
import java.util.Random
import javax.imageio.ImageIO

private const val sourceLimit = 32 shl 20
private const val pngLimit = 786_387

/** Measures the Android decoder calls and applies real source subsampling in ImageIO. */
internal object BitmapFactory {
    class Options {
        var inJustDecodeBounds = false
        var inSampleSize = 1
        var inScaled = true
        var inPreferredConfig = Bitmap.Config.ARGB_8888
        var outWidth = -1
        var outHeight = -1
        var outMimeType: String? = null
    }

    var sample = 0
    var dimensions: Pair<Int, Int>? = null
    var ignoreSample = false
    fun decodeByteArray(data: ByteArray, offset: Int, size: Int, options: Options = Options()): Bitmap? {
        ImageIO.createImageInputStream(ByteArrayInputStream(data, offset, size)).use { input ->
            val reader = ImageIO.getImageReaders(input).asSequence().firstOrNull() ?: return null
            try {
                reader.input = input
                if (options.inJustDecodeBounds) {
                    options.outWidth = dimensions?.first ?: reader.getWidth(0)
                    options.outHeight = dimensions?.second ?: reader.getHeight(0)
                    options.outMimeType = "image/${reader.formatName.lowercase()}"
                    return null
                }
                sample = options.inSampleSize
                val params = reader.defaultReadParam
                if (!ignoreSample) params.setSourceSubsampling(sample, sample, 0, 0)
                return Bitmap(reader.read(0, params))
            } finally {
                reader.dispose()
            }
        }
    }
}

/** Tracks live bitmaps, including error paths in scaling and compression. */
internal class Bitmap(private val pixels: BufferedImage) {
    enum class Config { ARGB_8888 }
    enum class CompressFormat { PNG }
    val width get() = pixels.width
    val height get() = pixels.height
    init { live++ }
    fun recycle() {
        live--
        pixels.flush()
    }
    fun compress(format: CompressFormat, quality: Int, out: OutputStream): Boolean {
        check(format == CompressFormat.PNG && quality == 100)
        return encode?.invoke(out) ?: ImageIO.write(pixels, "png", out)
    }
    companion object {
        var live = 0
        var encode: ((OutputStream) -> Boolean)? = null
        fun createScaledBitmap(src: Bitmap, w: Int, h: Int, filter: Boolean): Bitmap {
            check(filter && w > 0 && h > 0)
            val dst = BufferedImage(w, h, BufferedImage.TYPE_INT_ARGB)
            val g = dst.createGraphics()
            try { g.drawImage(src.pixels, 0, 0, w, h, null) } finally { g.dispose() }
            return Bitmap(dst)
        }
    }
}

/** Supplies a known byte count without allocating a provider-sized byte array. */
private class Source(val length: Int, val prefix: ByteArray = byteArrayOf()) : InputStream() {
    var consumed = 0
    var closed = false
    override fun read(): Int {
        if (consumed == length) return -1
        consumed++
        return 0
    }
    override fun read(b: ByteArray, off: Int, len: Int): Int {
        if (consumed == length) return -1
        val n = minOf(len, length - consumed)
        b.fill(0, off, off + n)
        if (consumed < prefix.size) prefix.copyInto(b, off, consumed, minOf(consumed + n, prefix.size))
        consumed += n
        return n
    }
    override fun close() { closed = true }
}

/** Encodes synthetic pixels entirely in memory. */
private fun picture(w: Int, h: Int, format: String, noise: Boolean = false): ByteArray {
    val image = BufferedImage(w, h, if (format == "png") BufferedImage.TYPE_INT_ARGB else BufferedImage.TYPE_INT_RGB)
    if (noise) {
        val random = Random(42)
        val pixels = (image.raster.dataBuffer as DataBufferInt).data
        for (i in pixels.indices) pixels[i] = random.nextInt()
    }
    image.setRGB(0, 0, 0x80446688.toInt())
    return ByteArrayOutputStream().also { check(ImageIO.write(image, format, it)) }.toByteArray()
}

/** Supplies a stream without querying a content provider or the clipboard. */
private fun read(input: InputStream?) = readClipboardPng { input }

/** Runs independent checks so failures in the original paths are all visible. */
fun main() {
    ImageIO.setUseCache(false)
    val png = picture(17, 11, "png")
    val jpeg = picture(35, 21, "jpeg")
    var failures = 0
    fun test(name: String, body: () -> Unit) {
        BitmapFactory.dimensions = null
        BitmapFactory.sample = 0
        BitmapFactory.ignoreSample = false
        Bitmap.encode = null
        Bitmap.live = 0
        try {
            body()
            check(Bitmap.live == 0) { "${Bitmap.live} unrecycled bitmaps" }
            println("PASS $name")
        } catch (e: IllegalStateException) {
            println("FAIL $name ${e.message}")
            failures++
        }
    }
    test("ordinary PNG") {
        check(png.contentEquals(read(png.inputStream())) && BitmapFactory.sample == 0)
        val nearLimit = picture(500, 380, "png", noise = true)
        check(nearLimit.size in 750_000..pngLimit)
        check(nearLimit.contentEquals(read(nearLimit.inputStream())) && BitmapFactory.sample == 0)
    }
    test("JPEG conversion") {
        val result = checkNotNull(read(jpeg.inputStream()))
        check(result[0] == 0x89.toByte() && ImageIO.read(result.inputStream()).width == 35)
    }
    test("empty and unreadable") {
        val stream = Source(0)
        check(read(null) == null && read(stream) == null && stream.closed)
        check(read(byteArrayOf(1, 2, 3).inputStream()) == null)
        val stalled = object : ByteArrayInputStream(png) {
            var reads = 0
            override fun read(b: ByteArray, off: Int, len: Int) = if (reads++ == 0) 0 else -1
        }
        check(read(stalled) == null && stalled.reads == 1)
    }
    test("truncated PNG") {
        check(read(png.copyOf(png.size - 12).inputStream()) == null)
    }
    test("provider failure and closure") {
        check(readClipboardPng { throw SecurityException() } == null)
        val stream = object : InputStream() {
            var closed = false
            override fun read(): Int = throw IOException("synthetic failure")
            override fun close() { closed = true }
        }
        check(read(stream) == null && stream.closed)
    }
    test("non-seekable short reads") {
        var opens = 0
        val result = readClipboardPng {
            opens++
            object : ByteArrayInputStream(png) {
                override fun available(): Int = error("untrusted provider size")
                override fun markSupported() = false
                override fun reset() = error("provider cannot seek")
                override fun read(b: ByteArray, off: Int, len: Int) = super.read(b, off, minOf(len, 3))
            }
        }
        check(opens == 1 && png.contentEquals(result))
    }
    test("bounded source") {
        val stream = Source(sourceLimit + 8192)
        val result = read(stream)
        check(stream.closed && stream.consumed == sourceLimit + 1 && result == null) {
            "consumed ${stream.consumed} bytes, returned ${result?.size}"
        }
    }
    test("exact source limit") {
        val stream = Source(sourceLimit, jpeg)
        val result = checkNotNull(read(stream))
        check(stream.closed && stream.consumed == sourceLimit && ImageIO.read(result.inputStream()).height == 21)
    }
    test("invalid bounds before decode") {
        for (bounds in listOf(0 to 2, -1 to 2, 8000 to 8001, 65536 to 65536, Int.MAX_VALUE to Int.MAX_VALUE)) {
            BitmapFactory.dimensions = bounds
            check(read(jpeg.inputStream()) == null && BitmapFactory.sample == 0) { "accepted $bounds" }
        }
    }
    test("sampling boundaries") {
        for ((size, sample) in listOf((2160 to 3840) to 1, (2161 to 3840) to 2, (8000 to 8000) to 4, (1 to 64_000_000) to 8)) {
            BitmapFactory.dimensions = size
            check(read(jpeg.inputStream()) != null && BitmapFactory.sample == sample) { "sample for $size" }
        }
    }
    test("oversized PNG sampled before expansion") {
        val source = picture(4096, 2304, "png")
        val result = checkNotNull(read(source.inputStream()))
        check(BitmapFactory.sample == 2) { "sample ${BitmapFactory.sample}" }
        val image = ImageIO.read(result.inputStream())
        check(image.width == 2048 && image.height == 1152)
        BitmapFactory.ignoreSample = true
        check(read(source.inputStream()) == null)
    }
    test("large noisy PNG shrinks and decodes") {
        val source = picture(1100, 852, "png", noise = true)
        check(source.size > (3 shl 20))
        val result = checkNotNull(read(source.inputStream()))
        val image = ImageIO.read(result.inputStream())
        println("PNG ${source.size} -> ${result.size} bytes, ${image.width} x ${image.height}")
        check(result.size <= pngLimit && image.width in 1 until 1100 && image.height in 1 until 852)
        val json = """{"version":2,"type":"android.clipboard","clipboard_png":"${Base64.getEncoder().encodeToString(result)}"}""" + "\n"
        check(json.length <= (1 shl 20)) { "android.clipboard line ${json.length} bytes" }
        println("android.clipboard line ${json.length} bytes")
    }
    test("oversized encoded output") {
        var attempts = 0
        Bitmap.encode = { out ->
            attempts++
            if (attempts == 1) {
                out.write(ByteArray(pngLimit))
                out.write(1)
                check((out as ByteArrayOutputStream).size() == pngLimit)
            } else out.write(png)
            true
        }
        val result = read(jpeg.inputStream())
        check(png.contentEquals(result) && attempts == 2) { "attempts $attempts, returned ${result?.size}" }
    }
    test("exact and repeated output limits") {
        val limit = ByteArray(pngLimit)
        Bitmap.encode = { it.write(limit); true }
        check(read(jpeg.inputStream())?.size == pngLimit)
        var attempts = 0
        Bitmap.encode = {
            attempts++
            it.write(0)
            it.write(limit)
            true
        }
        check(read(jpeg.inputStream()) == null && attempts == 4)
    }
    test("encoder returns false") {
        Bitmap.encode = {
            it.write(1)
            false
        }
        check(read(jpeg.inputStream()) == null)
        Bitmap.encode = { true }
        check(read(jpeg.inputStream()) == null)
    }
    test("encoder throws") {
        Bitmap.encode = { throw IOException("synthetic failure") }
        check(read(jpeg.inputStream()) == null)
        Bitmap.encode = { throw OutOfMemoryError("synthetic failure") }
        check(read(jpeg.inputStream()) == null)
    }
    check(failures == 0) { "$failures failed" }
}
