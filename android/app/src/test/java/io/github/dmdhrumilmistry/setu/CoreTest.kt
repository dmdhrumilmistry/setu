package io.github.dmdhrumilmistry.setu

import io.github.dmdhrumilmistry.setu.core.derToRaw
import io.github.dmdhrumilmistry.setu.core.fixed32
import io.github.dmdhrumilmistry.setu.core.uncompressedPoint
import io.github.dmdhrumilmistry.setu.session.BellDetector
import io.github.dmdhrumilmistry.setu.session.OutputRing
import java.security.KeyPairGenerator
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SignatureFormatTest {
    /** The Keystore signs in DER; hosts verify r||s (P1363), as the JDK's P1363 format does. */
    @Test
    fun derToRawMatchesP1363() {
        val gen = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }
        repeat(50) {
            val kp = gen.generateKeyPair()
            val msg = "setu/v1/device\nnonce\naa\nbb $it".toByteArray()
            val der = Signature.getInstance("SHA256withECDSA").run { initSign(kp.private); update(msg); sign() }
            val raw = derToRaw(der)
            assertEquals(64, raw.size)
            val ok = Signature.getInstance("SHA256withECDSAinP1363Format").run { initVerify(kp.public); update(msg); verify(raw) }
            assertTrue("raw signature verifies", ok)
            val point = uncompressedPoint(kp.public as ECPublicKey)
            assertEquals(65, point.size)
            assertEquals(4.toByte(), point[0])
        }
    }

    @Test
    fun fixed32PadsAndTrims() {
        assertArrayEquals(ByteArray(31) + byteArrayOf(5), fixed32(byteArrayOf(5)))
        val withSign = byteArrayOf(0) + ByteArray(32) { 0xff.toByte() }
        assertArrayEquals(ByteArray(32) { 0xff.toByte() }, fixed32(withSign))
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsGarbage() {
        derToRaw(byteArrayOf(0x30, 0x03, 0x02, 0x01))
    }
}

class OutputRingTest {
    @Test
    fun keepsEverythingUntilFull() {
        val r = OutputRing(16)
        r.append("abc".toByteArray())
        r.append("def".toByteArray())
        assertEquals("abcdef", r.snapshot().decodeToString())
    }

    @Test
    fun dropsOldestAndStartsAtALine() {
        val r = OutputRing(16)
        r.append("first line\nsecond\nthird".toByteArray())
        // Kept: the last 16 bytes ("ne\nsecond\nthird"), cut after the first newline.
        assertEquals("second\nthird", r.snapshot().decodeToString())
        r.clear()
        assertEquals(0, r.snapshot().size)
        r.append(ByteArray(40) { 'x'.code.toByte() })
        assertEquals(16, r.snapshot().size)
    }
}

class BellDetectorTest {
    private fun bells(vararg chunks: String): Boolean {
        val d = BellDetector()
        return chunks.map { d.scan(it.toByteArray()) }.any { it }
    }

    @Test
    fun aBellRings() = assertTrue(bells("done\u0007"))

    @Test
    fun aTitleIsNotABell() {
        // Shells set the window title like this at every prompt.
        assertFalse(bells("\u001b]0;user@host: ~\u0007$ "))
        assertFalse(bells("\u001b]2;title\u001b\\"))
        assertFalse(bells("\u001b]0;split ", "across chunks\u0007"))
        assertTrue(bells("\u001b]0;t\u0007", "then a real one\u0007"))
    }
}
