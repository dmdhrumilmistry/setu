package io.github.dmdhrumilmistry.setu.core

import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyInfo
import android.security.keystore.KeyProperties
import android.security.keystore.StrongBoxUnavailableException
import java.security.KeyFactory
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.PrivateKey
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import setukit.Setukit
import setukit.Signer

/**
 * This phone's device key: hosts remember a device by it, so a phone that
 * proved a share's password (or a pairing code) once joins without it
 * afterwards, and `setu share --trust-device` can approve it by its
 * fingerprint.
 *
 * The P-256 key is generated inside the Android Keystore, in StrongBox when
 * the phone has one, and cannot be exported. The Go core builds each
 * connection's transcript, and checks every signature against the public
 * key before sending it.
 */
class DeviceKey private constructor(private val alias: String) : Signer {
    private val keyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }
    private val privateKey: PrivateKey = (keyStore.getEntry(alias, null) as KeyStore.PrivateKeyEntry).privateKey
    private val publicKeyBytes: ByteArray =
        uncompressedPoint(keyStore.getCertificate(alias).publicKey as ECPublicKey)

    /** How hosts name this device, e.g. "3f2a-91c0-77de-0b4e-a1c9". */
    val fingerprint: String = Setukit.deviceFingerprint(publicKeyBytes)

    /** Where the key lives: "StrongBox", "secure hardware" or "software". */
    val protection: String = run {
        val info = KeyFactory.getInstance(privateKey.algorithm, KEYSTORE).getKeySpec(privateKey, KeyInfo::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            when (info.securityLevel) {
                KeyProperties.SECURITY_LEVEL_STRONGBOX -> "StrongBox"
                KeyProperties.SECURITY_LEVEL_TRUSTED_ENVIRONMENT -> "Secure hardware (TEE)"
                else -> "Software"
            }
        } else {
            @Suppress("DEPRECATION")
            if (info.isInsideSecureHardware) "Secure hardware" else "Software"
        }
    }

    override fun publicKey(): ByteArray = publicKeyBytes

    /** Called by the Go core, on its threads. */
    override fun signTranscript(transcript: ByteArray?): ByteArray {
        requireNotNull(transcript)
        val s = Signature.getInstance("SHA256withECDSA")
        s.initSign(privateKey)
        s.update(transcript)
        // The Keystore returns DER; the protocol uses raw r||s (WebCrypto's).
        return derToRaw(s.sign())
    }

    companion object {
        private const val KEYSTORE = "AndroidKeyStore"
        private const val ALIAS = "setu-device-key"

        fun loadOrCreate(alias: String = ALIAS): DeviceKey {
            val ks = KeyStore.getInstance(KEYSTORE).apply { load(null) }
            if (!ks.containsAlias(alias)) generate(alias)
            return DeviceKey(alias)
        }

        /** Forgets the key: hosts will treat this phone as a new device. */
        fun reset(alias: String = ALIAS) {
            val ks = KeyStore.getInstance(KEYSTORE).apply { load(null) }
            if (ks.containsAlias(alias)) ks.deleteEntry(alias)
        }

        private fun generate(alias: String) {
            fun spec(strongBox: Boolean) = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
                .setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1"))
                .setDigests(KeyProperties.DIGEST_SHA256)
                .setIsStrongBoxBacked(strongBox)
                .build()
            val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, KEYSTORE)
            try {
                generator.initialize(spec(strongBox = true))
                generator.generateKeyPair()
            } catch (_: StrongBoxUnavailableException) {
                generator.initialize(spec(strongBox = false))
                generator.generateKeyPair()
            }
        }
    }
}

/** The 65-byte uncompressed point (0x04 || X || Y) of a P-256 public key. */
fun uncompressedPoint(key: ECPublicKey): ByteArray =
    byteArrayOf(4) + fixed32(key.w.affineX.toByteArray()) + fixed32(key.w.affineY.toByteArray())

/** A big-endian integer as exactly 32 bytes (BigInteger adds a sign byte or drops leading zeros). */
fun fixed32(b: ByteArray): ByteArray {
    val trimmed = b.dropWhile { it == 0.toByte() }.toByteArray()
    require(trimmed.size <= 32) { "integer longer than 32 bytes" }
    return ByteArray(32 - trimmed.size) + trimmed
}

/**
 * Converts a DER ECDSA signature (SEQUENCE { INTEGER r, INTEGER s }) to the
 * 64-byte r||s form.
 */
fun derToRaw(der: ByteArray): ByteArray {
    var i = 0
    fun byte(): Int = der[i++].toInt() and 0xff
    fun length(): Int {
        val first = byte()
        if (first < 0x80) return first
        var n = 0
        repeat(first and 0x7f) { n = (n shl 8) or byte() }
        return n
    }
    fun integer(): ByteArray {
        require(byte() == 0x02) { "signature: expected INTEGER" }
        val len = length()
        require(len in 1..33 && i + len <= der.size) { "signature: bad INTEGER" }
        return der.copyOfRange(i, i + len).also { i += len }
    }
    require(byte() == 0x30) { "signature: expected SEQUENCE" }
    require(length() == der.size - i) { "signature: bad length" }
    val r = integer()
    val s = integer()
    require(i == der.size) { "signature: trailing data" }
    return fixed32(r) + fixed32(s)
}
