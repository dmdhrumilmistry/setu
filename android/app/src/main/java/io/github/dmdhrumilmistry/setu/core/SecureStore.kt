package io.github.dmdhrumilmistry.setu.core

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.AtomicFile
import java.io.File
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * A file encrypted with an AES-256-GCM key that lives in the Android
 * Keystore (in secure hardware where the phone has it) and cannot be
 * exported. Even a copy of the app's files, or a backup, is useless off this
 * phone. It lives in noBackupFilesDir, and the app turns backups off too.
 *
 * The key works while the phone is locked, so background reconnects can read
 * the saved invite links and resume tokens.
 */
class SecureStore(private val file: File, private val alias: String) {
    private val keyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }

    private fun key(): SecretKey {
        (keyStore.getEntry(alias, null) as? KeyStore.SecretKeyEntry)?.let { return it.secretKey }
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        generator.init(
            KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return generator.generateKey()
    }

    /** The decrypted contents, or null when nothing was saved yet. */
    @Synchronized
    fun read(): ByteArray? {
        if (!file.exists()) return null
        val all = AtomicFile(file).readFully()
        require(all.size > IV_SIZE) { "the app's storage is damaged" }
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BITS, all, 0, IV_SIZE))
        // The file name is authenticated too, so files cannot be swapped.
        cipher.updateAAD(alias.toByteArray())
        return cipher.doFinal(all, IV_SIZE, all.size - IV_SIZE)
    }

    @Synchronized
    fun write(data: ByteArray) {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key()) // the Keystore picks a fresh IV
        cipher.updateAAD(alias.toByteArray())
        val sealed = cipher.iv + cipher.doFinal(data)
        file.parentFile?.mkdirs()
        val atomic = AtomicFile(file)
        val out = atomic.startWrite()
        try {
            out.write(sealed)
            atomic.finishWrite(out)
        } catch (e: Exception) {
            atomic.failWrite(out)
            throw e
        }
    }

    /** Deletes the file and its key. */
    @Synchronized
    fun destroy() {
        AtomicFile(file).delete()
        if (keyStore.containsAlias(alias)) keyStore.deleteEntry(alias)
    }

    private companion object {
        const val KEYSTORE = "AndroidKeyStore"
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val IV_SIZE = 12
        const val TAG_BITS = 128
    }
}
