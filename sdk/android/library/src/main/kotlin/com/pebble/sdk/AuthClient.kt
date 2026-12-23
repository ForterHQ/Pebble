package com.pebble.sdk

import android.content.Context
import android.os.Build
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.channels.trySendBlocking
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.onSubscription
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import java.time.Instant
import java.util.Base64
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

internal data class AccountKey(val principal: String, val generation: Long)
internal data class AuthState(val session: AuthSession? = null, val generation: Long = 0, val account: AccountKey? = null)

class AuthClient internal constructor(
    private val context: Context,
    val baseURL: HttpUrl,
    private val environment: PebbleEnvironment,
    client: OkHttpClient,
    private val scope: CoroutineScope,
    private val persistSession: Boolean,
    private val notificationLanguage: () -> NotificationLanguage,
) {
    private val http = client.newBuilder().followRedirects(false).followSslRedirects(false).build()
    private val streaming = http.newBuilder().readTimeout(45, TimeUnit.SECONDS).callTimeout(0, TimeUnit.SECONDS).build()
    private val store = SessionStore(context, "$baseURL|${environment.wireName}")
    private val mutex = Mutex()
    private val state = MutableStateFlow(AuthState())
    internal val states = state.asStateFlow()
    private val messages = MutableSharedFlow<AuthEvent>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    private val userState = MutableStateFlow<User?>(null)
    val users = userState.asStateFlow()
    val currentSession: AuthSession? get() = state.value.session
    val currentUser: User? get() = userState.value
    private var refreshTask: Deferred<AuthSession>? = null
    private var eventsJob: Job? = null
    private var eventsEnabled = false

    fun events() = messages.onSubscription { if (currentSession != null) emit(AuthEvent.INITIAL_SESSION) }

    suspend fun restoreSession() = withContext(Dispatchers.IO) {
        mutex.withLock {
            if (currentSession == null && persistSession) {
                store.load()?.let { install(it, AuthEvent.INITIAL_SESSION, save = false) }
            }
        }
    }

    suspend fun restore(credentials: AuthSession) = withContext(Dispatchers.IO) {
        mutex.withLock { install(credentials, AuthEvent.SIGNED_IN) }
    }

    fun user(): User = currentUser ?: throw AuthAPIError("AUTH_REQUIRED", "请先登录", 401)

    private fun install(session: AuthSession, event: AuthEvent, save: Boolean = true) {
        if (save && persistSession) {
            store.save(session)
            store.deleteAppleLogin()
        }
        val previous = state.value
        val generation = previous.generation + 1
        val account = previous.account?.takeIf { it.principal == session.user.principal }
            ?: AccountKey(session.user.principal, generation)
        refreshTask?.cancel()
        refreshTask = null
        stopEventRequest()
        state.value = AuthState(session, generation, account)
        if (userState.value?.principal == session.user.principal) {
            userState.value?.apply(session.user)
        } else {
            userState.value?.signedOut()
            userState.value = User(this, session.user)
        }
        messages.tryEmit(event)
        connectEvents()
    }

    private fun publishProfile(record: UserPayload, previous: UserPayload? = null) {
        val current = requireSession()
        if (record.principal != current.user.principal) throw PebbleException.AccountMismatch()
        if (record == current.user || !accepts(record, current.user, previous)) return
        val updated = current.copy(user = record)
        if (persistSession) store.save(updated)
        state.value = state.value.copy(session = updated)
        userState.value?.apply(record)
        if (!current.user.sameProfile(record)) messages.tryEmit(AuthEvent.USER_UPDATED)
    }

    private fun accepts(incoming: UserPayload, current: UserPayload, previous: UserPayload?): Boolean {
        if (incoming.updated != null && current.updated != null && incoming.updated != current.updated) {
            return incoming.updated > current.updated
        }
        return previous == null || previous == current
    }

    private fun reset() {
        refreshTask?.cancel()
        refreshTask = null
        stopEventRequest()
        state.value = AuthState(generation = state.value.generation + 1)
        userState.value?.signedOut()
        userState.value = null
        try {
            if (persistSession) store.delete()
        } finally {
            messages.tryEmit(AuthEvent.SIGNED_OUT)
        }
    }

    suspend fun clearLocalSession() = withContext(Dispatchers.IO) { mutex.withLock { reset() } }

    suspend fun logout() = withContext(Dispatchers.IO) {
        mutex.withLock {
            val previous = currentSession
            try {
                reset()
            } finally {
                if (previous != null) scope.launch {
                    try {
                        val request = authRequest("logout", stringBody("refresh_token" to previous.refreshToken))
                        transport(RequestSigner.sign(request, previous))
                    } catch (_: IOException) {
                    } catch (_: AuthAPIError) {
                    }
                }
            }
        }
    }

    private fun requireSession(): AuthSession = currentSession ?: throw AuthAPIError("AUTH_REQUIRED", "请先登录", 401)
    private fun assertGeneration(version: Long) {
        if (state.value.generation != version) throw PebbleException.AccountMismatch()
    }
    private suspend fun endSession(version: Long) = withContext(Dispatchers.IO) {
        mutex.withLock { if (state.value.generation == version && currentSession != null) reset() }
    }

    internal fun request(path: String, body: JsonObject? = null): Request {
        val url = baseURL.newBuilder().addPathSegments(path).build()
        return Request.Builder().url(url)
            .header("X-Sync-Environment", environment.wireName)
            .apply { if (body != null) post(body.toString().toRequestBody(JSON_TYPE)) }.build()
    }

    private fun authRequest(path: String, body: JsonObject? = null) = request("api/auth/v1/$path", body)
        .newBuilder()
        .header("Accept-Language", notificationLanguage().acceptLanguage)
        .header("User-Agent", "${context.applicationInfo.loadLabel(context.packageManager).toString().replace('/', '-')}/${appVersion()}")
        .build()

    private fun appVersion() = context.packageManager.getPackageInfo(context.packageName, 0).versionName ?: "1.0"
    private suspend fun deviceFields() = withContext(Dispatchers.IO) {
        val pkg = context.packageManager.getPackageInfo(context.packageName, 0)
        @Suppress("DEPRECATION")
        val build = if (Build.VERSION.SDK_INT >= 28) pkg.longVersionCode else pkg.versionCode.toLong()
        mapOf("device_id" to store.installationID(), "device_platform" to "android",
            "device_model" to Build.MODEL, "device_os_version" to Build.VERSION.RELEASE,
            "app_version" to (pkg.versionName ?: "1.0"), "app_build" to build.toString())
    }

    private suspend fun call(path: String, body: JsonObject? = null, signed: Boolean = false): ByteArray {
        val request = authRequest(path, body)
        return if (signed) send(request) else transport(request)
    }
    private suspend fun sessionCall(path: String, fields: Map<String, String>, signed: Boolean = false): AuthSession {
        val initial = state.value
        val json = JsonObject(fields.mapValues { JsonPrimitive(it.value) })
        val data = if (signed) send(authRequest(path, json), initial.generation) else call(path, json)
        val result = wire.decodeFromString<AuthSession>(data.decodeToString())
        withContext(Dispatchers.IO) {
            mutex.withLock {
                assertGeneration(initial.generation)
                if (signed && initial.session?.user?.principal != result.user.principal) throw PebbleException.AccountMismatch()
                install(result, AuthEvent.SIGNED_IN)
            }
        }
        return result
    }

    private suspend fun loginCall(path: String, fields: Map<String, String>) = sessionCall(path, deviceFields() + fields)
    private suspend inline fun <reified T> decode(path: String, body: JsonObject? = null, signed: Boolean = false): T =
        wire.decodeFromString(call(path, body, signed).decodeToString())

    suspend fun methods(): AuthCapabilities {
        val request = authRequest("methods")
        val url = request.url.newBuilder().addQueryParameter("platform", "android").build()
        return wire.decodeFromString(transport(request.newBuilder().url(url).build()).decodeToString())
    }
    suspend fun requestCode(
        target: String, channel: String = "email", purpose: String = "login", locale: String? = null, region: String? = null,
    ): VerificationChallenge {
        val language = notificationLanguage()
        val signed = purpose == "bind" || purpose == "reverify"
        return decode(if (signed) "me/challenges" else "challenges",
            stringBody("target" to target, "channel" to channel, "purpose" to purpose,
                "locale" to (locale ?: language.locale), "region" to (region ?: language.region)), signed)
    }

    suspend fun verifyCode(
        challenge: VerificationChallenge, target: String, code: String, channel: String = "email",
        purpose: String = "login", password: String = "", name: String = "",
    ) = loginCall("verify", verification(challenge, channel, target, code) +
        mapOf("purpose" to purpose, "password" to password, "name" to name))

    suspend fun login(target: String, password: String, channel: String = "email") =
        loginCall("password/login", mapOf("channel" to channel, "target" to target, "password" to password))
    suspend fun loginAnonymously() = loginCall("anonymous", emptyMap())

    private fun verification(challenge: VerificationChallenge, channel: String, target: String, code: String) =
        mapOf("challenge_id" to challenge.challengeID, "channel" to channel, "target" to target, "code" to code)

    suspend fun resetPassword(challenge: VerificationChallenge, channel: String, target: String, code: String, password: String) {
        val fields = verification(challenge, channel, target, code) + mapOf("purpose" to "reset", "password" to password)
        call("password/reset", JsonObject(fields.mapValues { JsonPrimitive(it.value) }))
    }
    suspend fun reverify(password: String) { call("me/reverify", stringBody("password" to password), true) }
    suspend fun reverify(challenge: VerificationChallenge, channel: String, target: String, code: String) {
        call("me/reverify", JsonObject(verification(challenge, channel, target, code).mapValues { JsonPrimitive(it.value) }), true)
    }
    suspend fun identities(): List<BoundIdentity> = decode("me/identities", signed = true)
    suspend fun devices(): List<AuthDevice> = decode("me/devices", signed = true)
    suspend fun sessions(): List<DeviceSession> = decode("me/sessions", signed = true)
    suspend fun revokeSession(sessionID: String) { call("me/sessions/revoke", stringBody("session_id" to sessionID), true) }
    suspend fun revokeDevice(deviceID: String) { call("me/devices/revoke", stringBody("device_id" to deviceID), true) }
    suspend fun bind(challenge: VerificationChallenge, channel: String, target: String, code: String, password: String = "") =
        sessionCall("me/bind", verification(challenge, channel, target, code) + mapOf("password" to password, "purpose" to "bind"), true)
    suspend fun unbind(identityID: String) {
        val generation = state.value.generation
        send(authRequest("me/unbind", stringBody("identity_id" to identityID)), generation)
        endSession(generation)
    }
    suspend fun changePassword(password: String) = sessionCall("me/password", mapOf("password" to password), true)
    suspend fun prepareOAuth(provider: String, binding: Boolean = false, browser: Boolean = provider == "apple"): OAuthChallenge {
        val generation = state.value.generation
        val fields = mutableMapOf("provider" to provider)
        val verifier = if (browser && provider == "apple") {
            val bytes = ByteArray(32).also(java.security.SecureRandom()::nextBytes)
            val value = Base64.getUrlEncoder().withoutPadding().encodeToString(bytes)
            val proof = java.security.MessageDigest.getInstance("SHA-256").digest(value.encodeToByteArray())
            fields["platform"] = "android"
            fields["code_challenge"] = Base64.getUrlEncoder().withoutPadding().encodeToString(proof)
            value
        } else null
        val challenge: OAuthChallenge = decode(if (binding) "me/oauth/prepare" else "oauth/prepare",
            JsonObject(fields.mapValues { JsonPrimitive(it.value) }), binding)
        val prepared = challenge.copy(browserVerifier = verifier)
        if (verifier != null && !binding && persistSession) withContext(Dispatchers.IO) {
            mutex.withLock {
                assertGeneration(generation)
                if (currentSession == null) store.saveAppleLogin(prepared)
            }
        }
        return prepared
    }
    suspend fun completeOAuth(challenge: OAuthChallenge, state: String, code: String = "", binding: Boolean = false): AuthSession {
        val verifier = challenge.browserVerifier
        if (state != challenge.state || (verifier == null && code.isEmpty())) throw PebbleException.InvalidResponse()
        val proof = if (verifier != null) mapOf("code_verifier" to verifier) else mapOf("code" to code)
        return sessionCall(if (binding) "me/oauth/complete" else "oauth/complete",
            deviceFields() + mapOf("challenge_id" to challenge.challengeID, "state" to state) + proof, binding)
    }
    suspend fun completeAppleLogin(challenge: OAuthChallenge, state: String, code: String = "", binding: Boolean = false): AuthSession {
        require(challenge.provider == "apple")
        return completeOAuth(challenge, state, code, binding)
    }

    // A browser callback may start a new app process after the app opened Apple.
    suspend fun resumeAppleLogin(state: String, cancelled: Boolean = false): AuthSession? {
        val challenge = withContext(Dispatchers.IO) {
            mutex.withLock {
                if (!persistSession || currentSession != null) return@withLock null
                val pending = store.loadAppleLogin() ?: return@withLock null
                val expired = pending.expiresAt <= java.time.Instant.now().epochSecond
                if (expired || (cancelled && pending.state == state)) store.deleteAppleLogin()
                pending.takeIf { !expired && !cancelled && it.state == state }
            }
        } ?: return null
        return completeAppleLogin(challenge, state)
    }

    suspend fun authorize(original: Request): Request = authorized(original, state.value.generation).first

    private suspend fun authorized(original: Request, version: Long): Pair<Request, AuthSession> {
        val url = original.url
        if (url.scheme != baseURL.scheme || url.host != baseURL.host || url.port != baseURL.port) throw PebbleException.InvalidResponse()
        if (requireSession().expiresAt <= Instant.now().epochSecond) refreshFor(version, null)
        assertGeneration(version)
        val credentials = requireSession()
        return RequestSigner.sign(original.newBuilder().header("Authorization", "Bearer ${credentials.accessToken}").build(), credentials) to credentials
    }

    suspend fun send(original: Request): ByteArray = send(original, state.value.generation)

    internal suspend fun sendProfileRequest(original: Request, account: AccountKey): ByteArray {
        val current = state.value
        if (current.account != account) throw PebbleException.AccountMismatch()
        return send(original, current.generation)
    }

    private suspend fun send(original: Request, version: Long): ByteArray {
        val (request, credentials) = authorized(original, version)
        return try {
            sendAuthorized(request, version)
        } catch (error: AuthAPIError) {
            if (!error.requiresAccessRefresh) throw error
            refreshFor(version, credentials)
            sendAuthorized(authorized(original, version).first, version)
        }
    }

    private suspend fun sendAuthorized(request: Request, version: Long): ByteArray {
        assertGeneration(version)
        return try {
            transport(request).also { assertGeneration(version) }
        } catch (error: AuthAPIError) {
            if (error.endsSession) endSession(version)
            throw error
        }
    }

    suspend fun refresh(): AuthSession = refreshFor(state.value.generation, null)
    internal suspend fun refreshIfCurrent(session: AuthSession) = refreshFor(state.value.generation, session)

    private suspend fun refreshFor(version: Long, rejected: AuthSession?): AuthSession {
        val task = mutex.withLock {
            assertGeneration(version)
            val existing = requireSession()
            if (rejected != null && rejected.accessToken != existing.accessToken) return existing
            refreshTask?.takeUnless { it.isCompleted } ?: scope.async {
                val request = RequestSigner.sign(authRequest("refresh", stringBody("refresh_token" to existing.refreshToken)), existing)
                val response = wire.decodeFromString<AuthSession>(sendAuthorized(request, version).decodeToString())
                withContext(Dispatchers.IO) {
                    mutex.withLock {
                        assertGeneration(version)
                        val current = requireSession().user
                        if (response.user.principal != current.principal) throw PebbleException.AccountMismatch()
                        val updated = if (accepts(response.user, current, existing.user)) response else response.copy(user = current)
                        if (persistSession) store.save(updated)
                        state.value = state.value.copy(session = updated)
                        userState.value?.apply(updated.user)
                        messages.tryEmit(AuthEvent.TOKEN_REFRESHED)
                        updated
                    }
                }
            }.also { refreshTask = it }
        }
        return task.await()
    }

    internal suspend fun profile(user: User, path: String, body: JsonObject? = null): ByteArray {
        val version = state.value.generation
        if (currentUser !== user) throw PebbleException.AccountMismatch()
        val previous = requireSession().user
        val response = send(authRequest(path, body), version)
        if (path != "me/avatar") withContext(Dispatchers.IO) {
            mutex.withLock {
                assertGeneration(version)
                if (currentUser !== user) throw PebbleException.AccountMismatch()
                publishProfile(wire.decodeFromString(response.decodeToString()), previous)
            }
        }
        return response
    }

    internal suspend fun startEvents() = mutex.withLock { eventsEnabled = true; connectEvents() }
    internal suspend fun stopEvents() = mutex.withLock { eventsEnabled = false; stopEventRequest() }
    private fun stopEventRequest() { eventsJob?.cancel(); eventsJob = null }
    private fun connectEvents() {
        if (!eventsEnabled || currentSession == null || eventsJob != null) return
        val version = state.value.generation
        eventsJob = scope.launch { runEvents(version) }
    }

    private suspend fun runEvents(version: Long) {
        var backoff = 1_000L
        while (state.value.generation == version) {
            var credentials: AuthSession? = null
            try {
                val original = authRequest("events").newBuilder().header("Accept", "text/event-stream").build()
                val signed = authorized(original, version)
                credentials = signed.second
                eventFrames(signed.first).collect { (event, data) ->
                    when (event) {
                        "user.updated" -> withContext(Dispatchers.IO) {
                            mutex.withLock {
                                assertGeneration(version)
                                publishProfile(wire.decodeFromString(data))
                                backoff = 1_000L
                            }
                        }
                        "session.ended" -> throw apiError(401, data)
                    }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: AuthAPIError) {
                if (error.endsSession) { endSession(version); return }
                if (error.requiresAccessRefresh) {
                    try { refreshFor(version, credentials) }
                    catch (cancelled: CancellationException) { throw cancelled }
                    catch (ended: AuthAPIError) { if (ended.endsSession) return }
                    catch (_: Exception) {}
                }
            } catch (_: Exception) {}
            delay(backoff + (0L..250L).random())
            backoff = minOf(backoff * 2, 30_000L)
        }
    }

    private fun eventFrames(request: Request) = callbackFlow {
        val call = streaming.newCall(request)
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) { close(e) }
            override fun onResponse(call: Call, response: Response) {
                try {
                    response.use {
                        val body = it.body ?: throw PebbleException.InvalidResponse()
                        if (!it.isSuccessful) throw apiError(it.code, it.peekBody(4096).string())
                        if (body.contentType()?.let { type -> type.type == "text" && type.subtype == "event-stream" } != true) {
                            throw PebbleException.InvalidResponse()
                        }
                        var event = ""
                        val data = mutableListOf<String>()
                        val source = body.source()
                        while (!source.exhausted()) {
                            val line = source.readUtf8LineStrict(1_048_576)
                            when {
                                line.isEmpty() -> {
                                    if (data.isNotEmpty() && trySendBlocking(event to data.joinToString("\n")).isFailure) return
                                    event = ""
                                    data.clear()
                                }
                                line.startsWith("event:") -> event = line.substring(6).removePrefix(" ")
                                line.startsWith("data:") -> data += line.substring(5).removePrefix(" ")
                            }
                        }
                    }
                    close()
                } catch (error: Exception) {
                    close(error)
                }
            }
        })
        awaitClose { call.cancel() }
    }

    private suspend fun transport(request: Request): ByteArray = suspendCancellableCoroutine { continuation ->
        val call = http.newCall(request)
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) { continuation.resumeWithException(e) }
            override fun onResponse(call: Call, response: Response) {
                try {
                    val bytes = response.use { it.body?.bytes() ?: byteArrayOf() }
                    if (!response.isSuccessful) throw apiError(response.code, bytes.decodeToString())
                    continuation.resume(bytes)
                } catch (e: Exception) {
                    continuation.resumeWithException(e)
                }
            }
        })
    }

    private fun apiError(status: Int, payload: String): AuthAPIError {
        val data = runCatching { parseObject(payload) }.getOrNull()
        return AuthAPIError(
            data?.text("code") ?: "HTTP_ERROR",
            data?.text("message") ?: "服务请求失败（$status）",
            status,
            payload,
        )
    }

    private companion object { val JSON_TYPE = "application/json".toMediaType() }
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
        auth.profile(this, "me/profile", JsonObject(buildMap {
            name?.let { put("name", JsonPrimitive(it)) }
            avatarJPEG?.let { put("avatar_jpeg", JsonPrimitive(Base64.getEncoder().encodeToString(it))) }
            extra?.let { put("extra", JsonObject(it)) }
        }))
    }
    suspend fun updateExtra(values: Map<String, JSONValue>) {
        auth.profile(this, "me/extra", JsonObject(mapOf("extra" to JsonObject(values))))
    }
    suspend fun downloadAvatar() = auth.profile(this, "me/avatar")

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
