package com.pebble.sdk

import android.content.Context
import android.os.Build
import com.pebble.sdk.rust.PebbleService
import com.pebble.sdk.rust.ServiceException
import com.pebble.sdk.rust.SessionListener
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.onSubscription
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import java.time.Instant
import java.util.Base64

class AuthClient internal constructor(
    private val context: Context,
    private val endpoint: String,
    private val environment: PebbleEnvironment,
    private val persistSession: Boolean,
    private val notificationLanguage: () -> NotificationLanguage,
    private val databaseDirectory: String,
    private val streams: ByteArray,
) {
    private val store = SessionStore(context, "$endpoint|${environment.wireName}")
    private val mutex = Mutex()
    private var closed = false
    private var native: PebbleService? = null
    private val userState = MutableStateFlow<User?>(null)
    private val credentials = MutableStateFlow<AuthSession?>(null)
    @Volatile private var storageFailure: Exception? = null
    val users = userState.asStateFlow()
    val currentUser: User? get() = users.value
    val currentSession: AuthSession? get() = credentials.value

    internal suspend fun service(): PebbleService = mutex.withLock {
        if (closed) throw CancellationException("Pebble client closed")
        native?.let { return@withLock it }
        val fields = withContext(Dispatchers.IO) {
            val pkg = context.packageManager.getPackageInfo(context.packageName, 0)
            @Suppress("DEPRECATION")
            val build = if (Build.VERSION.SDK_INT >= 28) pkg.longVersionCode else pkg.versionCode.toLong()
            stringBody("device_id" to store.installationID(), "device_platform" to "android",
                "device_model" to Build.MODEL, "device_os_version" to Build.VERSION.RELEASE,
                "app_version" to (pkg.versionName ?: "1.0"), "app_build" to build.toString())
        }
        rust {
            PebbleService.open(endpoint, environment.wireName, "Pebble-Android/1",
                notificationLanguage().acceptLanguage, environment == PebbleEnvironment.DEVELOPMENT,
                fields.toString().encodeToByteArray(), databaseDirectory, streams)
        }.also { service ->
            service.setSessionListener(object : SessionListener {
                override fun credentialsChanged(credentials: ByteArray?) {
                    val session = credentials?.let { wire.decodeFromString<AuthSession>(it.decodeToString()) }
                    try {
                        if (persistSession) {
                            if (credentials == null) store.delete()
                            else {
                                store.save(credentials)
                                if (currentSession?.sessionID != session?.sessionID) store.deleteAppleLogin()
                            }
                        }
                        storageFailure = null
                    } catch (failure: Exception) { storageFailure = failure }
                    val previousSession = currentSession
                    this@AuthClient.credentials.value = session
                    val user = currentUser
                    if (session != null && user?.principal == session.user.principal && previousSession?.sessionID == session.sessionID) user.apply(session.user)
                    else {
                        user?.signedOut()
                        userState.value = session?.let { User(this@AuthClient, it.user) }
                    }
                }
            })
            native = service
        }
    }

    suspend fun restoreSession() {
        if (persistSession) {
            val stored = withContext(Dispatchers.IO) { store.load() }
            if (stored != null) restoreBytes(stored)
        }
    }

    suspend fun restore(session: AuthSession) {
        restoreBytes(wire.encodeToString(session).encodeToByteArray())
    }

    private suspend fun restoreBytes(credentials: ByteArray) {
        val client = service()
        withContext(Dispatchers.IO) { rust { client.restoreSession(credentials) } }
        storageFailure?.let { throw it }
    }

    internal suspend fun setForeground(active: Boolean) = rust { service().setForeground(active) }

    internal suspend fun close() {
        mutex.withLock {
            closed = true
            native?.shutdown()
            native?.close()
            native = null
            credentials.value = null
            currentUser?.signedOut()
            userState.value = null
        }
    }

    suspend fun logout() {
        rust { service().logout() }
        storageFailure?.let { throw it }
    }

    suspend fun refresh(): AuthSession {
        rust { service().refreshSession() }
        storageFailure?.let { throw it }
        return currentSession ?: throw PebbleException.Unauthenticated()
    }

    internal suspend fun call(operation: String, fields: JsonObject = emptyObject): ByteArray {
        val response = rust { service().call(operation, fields.toString().encodeToByteArray()) }
        storageFailure?.let { throw it }
        return response
    }

    internal suspend fun profile(user: User, operation: String, fields: JsonObject = emptyObject): ByteArray {
        if (user !== currentUser) throw PebbleException.AccountMismatch()
        return call(operation, fields)
    }

    private suspend fun sessionCall(operation: String, fields: Map<String, String>): AuthSession {
        call(operation, JsonObject(fields.mapValues { JsonPrimitive(it.value) }))
        return currentSession ?: throw PebbleException.Unauthenticated()
    }

    private suspend fun loginCall(operation: String, fields: Map<String, String>) = sessionCall(operation, fields)

    private suspend inline fun <reified T> decode(operation: String, fields: JsonObject = emptyObject): T =
        wire.decodeFromString(call(operation, fields).decodeToString())

    suspend fun methods(): AuthCapabilities = decode("methods")

    suspend fun requestCode(
        target: String, channel: String = "email", purpose: String = "login", locale: String? = null, region: String? = null,
    ): VerificationChallenge {
        val language = notificationLanguage()
        return decode("requestCode",
            stringBody("target" to target, "channel" to channel, "purpose" to purpose,
                "locale" to (locale ?: language.locale), "region" to (region ?: language.region)))
    }

    suspend fun verifyCode(
        challenge: VerificationChallenge, target: String, code: String, channel: String = "email",
        purpose: String = "login", password: String = "", name: String = "",
    ) = loginCall("verifyCode", verification(challenge, channel, target, code) +
        mapOf("purpose" to purpose, "password" to password, "name" to name))

    suspend fun login(target: String, password: String, channel: String = "email"): AuthSession {
        rust { service().login(com.pebble.sdk.rust.LoginInput(channel, target, password)) }
        return updatedLoginSession()
    }

    suspend fun loginAnonymously(): AuthSession {
        rust { service().loginAnonymously() }
        return updatedLoginSession()
    }

    private fun updatedLoginSession(): AuthSession {
        storageFailure?.let { throw it }
        return currentSession ?: throw PebbleException.Unauthenticated()
    }

    private fun verification(challenge: VerificationChallenge, channel: String, target: String, code: String) =
        mapOf("challenge_id" to challenge.challengeID, "channel" to channel, "target" to target, "code" to code)

    suspend fun resetPassword(challenge: VerificationChallenge, channel: String, target: String, code: String, password: String) {
        val fields = verification(challenge, channel, target, code) + mapOf("purpose" to "reset", "password" to password)
        call("resetPassword", JsonObject(fields.mapValues { JsonPrimitive(it.value) }))
    }
    suspend fun reverify(password: String) { call("reverify", stringBody("password" to password) ) }
    suspend fun reverify(challenge: VerificationChallenge, channel: String, target: String, code: String) {
        call("reverify", JsonObject(verification(challenge, channel, target, code).mapValues { JsonPrimitive(it.value) }) )
    }
    suspend fun identities(): List<BoundIdentity> = decode("identities")
    suspend fun devices(): List<AuthDevice> = decode("devices")
    suspend fun sessions(): List<DeviceSession> = decode("sessions")
    suspend fun revokeSession(sessionID: String) { call("revokeSession", stringBody("session_id" to sessionID) ) }
    suspend fun revokeDevice(deviceID: String) { call("revokeDevice", stringBody("device_id" to deviceID) ) }
    suspend fun bind(challenge: VerificationChallenge, channel: String, target: String, code: String, password: String = "") =
        sessionCall("bind", verification(challenge, channel, target, code) + mapOf("password" to password, "purpose" to "bind") )
    suspend fun unbind(identityID: String) { call("unbind", stringBody("identity_id" to identityID)) }

    suspend fun changePassword(password: String) = sessionCall("changePassword", mapOf("password" to password) )
    suspend fun prepareOAuth(provider: String, binding: Boolean = false, browser: Boolean = provider == "apple"): OAuthChallenge {
        val challenge: OAuthChallenge = decode("prepareOAuth", JsonObject(mapOf(
            "provider" to JsonPrimitive(provider), "binding" to JsonPrimitive(binding), "browser" to JsonPrimitive(browser),
        )))
        if (challenge.browserVerifier != null && !binding && persistSession && currentSession == null) {
            withContext(Dispatchers.IO) { store.saveAppleLogin(challenge) }
        }
        return challenge
    }

    suspend fun completeOAuth(challenge: OAuthChallenge, state: String, code: String = "", binding: Boolean = false): AuthSession {
        val verifier = challenge.browserVerifier
        if (state != challenge.state || (verifier == null && code.isEmpty())) throw PebbleException.InvalidResponse()
        val proof = if (verifier != null) "code_verifier" to verifier else "code" to code
        call("completeOAuth", JsonObject(stringBody("challenge_id" to challenge.challengeID, "state" to state, proof) +
            ("binding" to JsonPrimitive(binding))))
        return currentSession ?: throw PebbleException.Unauthenticated()
    }

    suspend fun resumeAppleLogin(state: String, cancelled: Boolean = false): AuthSession? {
        val challenge = withContext(Dispatchers.IO) {
            if (!persistSession || currentSession != null) return@withContext null
            val pending = store.loadAppleLogin() ?: return@withContext null
            val expired = pending.expiresAt <= Instant.now().epochSecond
            if (expired || (cancelled && pending.state == state)) store.deleteAppleLogin()
            pending.takeIf { !expired && !cancelled && it.state == state }
        } ?: return null
        return completeOAuth(challenge, state)
    }
}

internal suspend inline fun <T> rust(block: () -> T): T = try { block() }
catch (error: ServiceException.Request) {
    val failure = error.failure
    throw when (failure.code) {
        "ACCOUNT_MISMATCH" -> PebbleException.AccountMismatch()
        "SYNC_PAUSED" -> PebbleException.SyncPaused()
        "CANCELLED" -> CancellationException(failure.message)
        "DATABASE", "UNSUPPORTED_FORMAT" -> PebbleException.Database(failure.message)
        else -> AuthAPIError(failure.code, failure.message, failure.status.toInt(), failure.fieldsJson)
    }
}

class User internal constructor(private val auth: AuthClient, initial: UserPayload) {
    private val record = MutableStateFlow(initial)
    val profile = record.asStateFlow()
    private val changes = MutableSharedFlow<UserChange>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    private val authenticated = MutableStateFlow(true)
    val principal = initial.principal
    val id get() = record.value.id
    val collectionID get() = record.value.collectionId
    val name get() = record.value.name
    val avatar get() = record.value.avatar
    val accountType get() = record.value.accountType
    val status get() = record.value.status
    val extra get() = record.value.extra
    val isAuthenticated get() = authenticated.value

    fun observeChanges() = changes.onSubscription { if (!isAuthenticated) emit(UserChange.SIGNED_OUT) }
    suspend fun refresh() { auth.profile(this, "me") }
    suspend fun update(name: String? = null, avatarJPEG: ByteArray? = null, extra: Map<String, JSONValue>? = null) {
        auth.profile(this, "updateProfile", JsonObject(buildMap {
            name?.let { put("name", JsonPrimitive(it)) }
            avatarJPEG?.let { put("avatar_jpeg", JsonPrimitive(Base64.getEncoder().encodeToString(it))) }
            extra?.let { put("extra", JsonObject(it)) }
        }))
    }
    suspend fun updateExtra(values: Map<String, JSONValue>) {
        auth.profile(this, "updateExtra", JsonObject(mapOf("extra" to JsonObject(values))))
    }
    suspend fun downloadAvatar() = auth.profile(this, "myAvatar")

    internal fun apply(value: UserPayload) {
        if (!isAuthenticated || value.principal != principal) return
        val previous = record.value
        record.value = value
        if (!previous.sameProfile(value)) changes.tryEmit(UserChange.UPDATED)
    }
    internal fun signedOut() {
        if (authenticated.compareAndSet(true, false)) changes.tryEmit(UserChange.SIGNED_OUT)
    }
}
