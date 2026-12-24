package com.pebble.sdk

import android.content.Context
import android.provider.Settings
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.AtomicFile
import java.io.File
import java.security.KeyStore
import java.security.MessageDigest
import java.util.UUID
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

internal fun identityHash(value: String) = MessageDigest.getInstance("SHA-256")
    .digest(value.encodeToByteArray()).joinToString("") { "%02x".format(it.toInt() and 0xff) }

internal class SessionStore(private val context: Context, identity: String) {
    private val prefs = context.getSharedPreferences("pebble.installation", Context.MODE_PRIVATE)
    private val directory = File(context.noBackupFilesDir, "Pebble/credentials")
    private val installation = AtomicFile(File(directory, "installation"))
    private val session = AtomicFile(File(directory, "session-" + identityHash(identity)))
    private val appleLogin = AtomicFile(File(directory, "apple-" + identityHash(identity)))

    private fun prepare() {
        directory.mkdirs()
        if (!prefs.getBoolean("installed", false)) {
            directory.listFiles()?.filter { it.name.startsWith("session-") || it.name.startsWith("apple-") }?.forEach { it.delete() }
            check(prefs.edit().putBoolean("installed", true).commit())
        }
    }

    fun installationID(): String = synchronized(lock) {
        prepare()
        Settings.Secure.getString(context.contentResolver, Settings.Secure.ANDROID_ID)
            ?.takeIf(String::isNotBlank)
            ?.let { value ->
                val scope = "com.pebble.sdk:${context.packageName}:$value"
                return@synchronized UUID.nameUUIDFromBytes(scope.encodeToByteArray()).toString()
            }
        read(installation) ?: UUID.randomUUID().toString().also { write(installation, it) }
    }
    fun save(value: ByteArray) = synchronized(lock) { prepare(); write(session, value) }
    fun load(): ByteArray? = synchronized(lock) { prepare(); readBytes(session) }
    fun delete() = synchronized(lock) { session.delete(); appleLogin.delete() }
    fun saveAppleLogin(challenge: OAuthChallenge) = synchronized(lock) { prepare(); write(appleLogin, wire.encodeToString(challenge)) }
    fun loadAppleLogin(): OAuthChallenge? = synchronized(lock) { prepare(); read(appleLogin)?.let { wire.decodeFromString(it) } }
    fun deleteAppleLogin() = synchronized(lock) { appleLogin.delete() }

    private fun key(): SecretKey {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        val alias = "com.pebble.sdk.session"
        return (store.getKey(alias, null) as? SecretKey) ?: KeyGenerator.getInstance(
            KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore",
        ).apply {
            init(KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .build())
        }.generateKey()
    }

    private fun write(file: AtomicFile, content: String) = write(file, content.encodeToByteArray())

    private fun write(file: AtomicFile, content: ByteArray) {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding").apply { init(Cipher.ENCRYPT_MODE, key()) }
        cipher.updateAAD(file.baseFile.name.encodeToByteArray())
        val value = cipher.iv + cipher.doFinal(content)
        val stream = file.startWrite()
        try {
            stream.write(value)
            file.finishWrite(stream)
        } catch (failure: Exception) {
            file.failWrite(stream)
            throw failure
        }
    }

    private fun read(file: AtomicFile): String? = readBytes(file)?.decodeToString()

    private fun readBytes(file: AtomicFile): ByteArray? {
        val value = try { file.readFully() } catch (_: java.io.FileNotFoundException) { return null }
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, value, 0, 12))
        cipher.updateAAD(file.baseFile.name.encodeToByteArray())
        return cipher.doFinal(value, 12, value.size - 12)
    }

    companion object { private val lock = Any() }
}
