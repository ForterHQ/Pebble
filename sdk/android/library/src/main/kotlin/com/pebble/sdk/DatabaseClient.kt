package com.pebble.sdk

import android.content.Context
import com.pebble.internal.android.Android as SyncBridge
import com.pebble.internal.android.Client as NativeClient
import com.pebble.internal.android.Wake
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.onSubscription
import kotlinx.coroutines.flow.takeWhile
import kotlinx.coroutines.flow.transformWhile
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.HttpUrl
import java.io.File
import java.time.Instant
import java.util.UUID
import kotlin.time.Duration

class DatabaseClient internal constructor(
    val baseURL: HttpUrl,
    private val context: Context,
    private val auth: AuthClient,
    private val environment: PebbleEnvironment,
    private val scope: CoroutineScope,
    private val parameters: Map<String, JSONValue>,
    private val includeDefaultStreams: Boolean,
    private val directory: File?,
    private val syncOnWrite: Boolean,
) {
    private val mutex = Mutex()
    private var engine: SyncDatabase? = null
    private var closed = false

    init {
        scope.launch {
            auth.states.collect { state ->
                mutex.withLock {
                    engine?.takeIf { it.account != state.account }?.let { it.close(); engine = null }
                }
            }
        }
    }

    private suspend fun database(): SyncDatabase = withContext(Dispatchers.IO) {
        mutex.withLock {
            check(!closed) { "Pebble 已关闭" }
            val account = auth.states.value.account ?: throw PebbleException.Unauthenticated()
            engine?.takeIf { it.account == account }?.let { return@withLock it }
            engine?.close()
            engine = null
            val identity = "${baseURL.toString().removeSuffix("/")}|${environment.wireName}|${account.principal}"
            val folder = directory ?: File(context.noBackupFilesDir, "Pebble")
            val path = File(folder, identityHash(identity) + ".pebble.sqlite")
            SyncDatabase(account, path, identity, context, baseURL, environment, parameters,
                includeDefaultStreams, syncOnWrite, auth, scope).also { engine = it }
        }
    }

    suspend fun reader() = DatabaseReader(database())
    suspend fun rows(collection: String) = database().runNative { decodeRows(it.rows(collection)) }
    suspend fun events(): Flow<DatabaseEvent> = database().events()
    suspend fun syncStatuses(): Flow<DatabaseSyncStatus> = database().statuses()
    suspend fun syncEnabled() = database().runNative { it.syncEnabled() }
    suspend fun setSyncEnabled(enabled: Boolean) = database().setSyncEnabled(enabled)
    suspend fun subscribe(selection: DatabaseSubscription) = database().subscribe(selection)
    suspend fun replaceSchema(schema: Map<String, JSONValue>) = database().write { it.replaceSchema(JsonObject(schema).toString()) }
    suspend fun replaceRawTables(tables: List<DatabaseRawTable>) = database().write { it.replaceRawTables(JsonArray(tables.map { table -> table.encode() }).toString()) }
    suspend fun createRawTableCRUDTriggers(table: String) = database().write { it.createRawTableCRUDTriggers(table) }
    suspend fun writeTransaction(statements: List<DatabaseSQL>) = database().write(queued = { it != 0L }) { it.write(wire.encodeToString(statements)) }
    suspend fun query(statement: DatabaseSQL): List<DatabaseRow> = database().query(statement)
    suspend fun watch(statement: DatabaseSQL): Flow<List<DatabaseRow>> = reader().watch(listOf(statement)).map { it.single() }
    internal suspend fun <T> withUserProfiles(account: AccountKey, action: (UserProfileCache) -> T): T {
        val db = database()
        if (db.account != account) throw PebbleException.AccountMismatch()
        return db.withUserProfiles(action)
    }
    suspend fun execute(mutation: DatabaseMutation) = database().execute(mutation)
    suspend fun syncInBackground() = database().syncInBackground()
    suspend fun synchronize() = database().synchronize()
    suspend fun requestCheckpoint() = database().requestCheckpoint()
    suspend fun syncDownloadProgress() = database().currentStatus().downloadProgress
    suspend fun syncPriorities() = database().currentStatus().priorities
    suspend fun syncStreams() = database().currentStatus().streams
    suspend fun syncFailures() = database().runNative { decodeRows(it.failures()) }
    suspend fun clearCache(clearLocal: Boolean = true, soft: Boolean = false, discardPending: Boolean = false) =
        database().clearCache(clearLocal, soft, discardPending)
    suspend fun triggerResync(clearProgress: Boolean = false, redownload: Boolean = false) =
        database().triggerResync(clearProgress, redownload)

    internal suspend fun start() = database().start()
    internal suspend fun stop() = withContext(Dispatchers.IO) { mutex.withLock { engine?.stop(); Unit } }
    internal suspend fun close() = withContext(Dispatchers.IO) {
        mutex.withLock { closed = true; engine?.close(); engine = null }
    }
}

class DatabaseReader internal constructor(private val database: SyncDatabase) {
    suspend fun read(statement: DatabaseSQL): List<DatabaseRow> = read(listOf(statement)).single()
    suspend fun read(statements: List<DatabaseSQL>): List<List<DatabaseRow>> = database.snapshot(statements, false).rows
    fun watch(statements: List<DatabaseSQL>): Flow<List<List<DatabaseRow>>> = database.watch(statements)
    fun <T> observe(statements: List<DatabaseSQL>, transform: (List<List<DatabaseRow>>) -> T): Flow<T> =
        watch(statements).map(transform).distinctUntilChanged()
}

sealed interface DatabaseSubscriptionState {
    data object Connecting : DatabaseSubscriptionState
    data object Syncing : DatabaseSubscriptionState
    data object Active : DatabaseSubscriptionState
    data object Reconnecting : DatabaseSubscriptionState
    data object Unsubscribed : DatabaseSubscriptionState
    data class Failed(val message: String) : DatabaseSubscriptionState
}

sealed interface DatabaseSubscriptionEvent {
    data class State(val state: DatabaseSubscriptionState) : DatabaseSubscriptionEvent
    data class Applied(val summary: DatabaseSyncSummary) : DatabaseSubscriptionEvent
}

class DatabaseSubscriptionHandle internal constructor(
    val id: UUID,
    val subscription: DatabaseSubscription,
    private val database: SyncDatabase,
) {
    private val current = MutableStateFlow<DatabaseSubscriptionState>(DatabaseSubscriptionState.Connecting)
    private val messages = MutableSharedFlow<DatabaseSubscriptionEvent>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val state = current.asStateFlow()
    fun events(): Flow<DatabaseSubscriptionEvent> = messages
        .onSubscription { emit(DatabaseSubscriptionEvent.State(current.value)) }
        .transformWhile { event ->
            emit(event)
            event != DatabaseSubscriptionEvent.State(DatabaseSubscriptionState.Unsubscribed)
        }
    suspend fun rows(table: String) = database.subscriptionRows(this, table)
    suspend fun unsubscribe() = database.unsubscribe(this, all = false)
    suspend fun unsubscribeAll() = database.unsubscribe(this, all = true)
    internal fun transition(state: DatabaseSubscriptionState) {
        if (current.value != state) {
            current.value = state
            messages.tryEmit(DatabaseSubscriptionEvent.State(state))
        }
    }
    internal fun applied(summary: DatabaseSyncSummary) { messages.tryEmit(DatabaseSubscriptionEvent.Applied(summary)) }
}

class DatabaseCheckpointRequest internal constructor(val id: Long, private val generation: Long, private val database: SyncDatabase) {
    suspend fun hasSynced() = database.checkpointHasSynced(id, generation)
    suspend fun waitForSync(timeout: Duration? = null) = database.waitForCheckpoint(id, generation, timeout)
}

@Serializable
internal data class ObservationVersion(val schema: Long, val tables: Map<String, Long>) {
    fun differs(previous: ObservationVersion, dependencies: List<String>) =
        schema != previous.schema || dependencies.any { tables[it] != previous.tables[it] }
}

@Serializable
internal data class Snapshot(
    val rows: List<List<DatabaseRow>>,
    val dependencies: List<String> = emptyList(),
    val version: ObservationVersion = ObservationVersion(0, emptyMap()),
)
@Serializable
private data class QueryResult(val rows: List<DatabaseRow>, val wrote: Boolean)
@Serializable
private data class CheckpointRows(val upserts: Long = 0, val deletes: Long = 0) {
    fun since(previous: CheckpointRows) =
        DatabaseSyncSummary((upserts - previous.upserts).toInt(), (deletes - previous.deletes).toInt())
}
@Serializable
private data class StoreStatus(
    val connected: Boolean,
    val connecting: Boolean,
    val downloading: DatabaseSyncDownloadProgress?,
    val queued: Long,
    val target: Long,
    val applied: Long,
    val failed: Long,
    @SerialName("checkpoint_rows") val checkpointRows: CheckpointRows = CheckpointRows(),
    @SerialName("confirmed_write_request") val checkpoint: Long? = null,
    @SerialName("subscription_errors") val subscriptionErrors: Map<Long, String>? = null,
    @SerialName("priority_status") val priorities: List<DatabaseSyncPriority>,
    val streams: List<DatabaseSyncStreamStatus>,
)
@Serializable
private data class EngineStatus(
    val store: StoreStatus,
    val applied: StoreStatus?,
    val updates: Long,
    val uploading: Boolean,
    @SerialName("credential_warnings") val credentialWarnings: Long,
    @SerialName("upload_error") val uploadError: DatabaseSyncError,
    @SerialName("download_error") val downloadError: DatabaseSyncError,
) {
    val needsCredentials get() = uploadError.status == 401 || downloadError.status == 401
    val retrying get() = uploadError.retryable || downloadError.retryable
    val errorMessage get() = listOf(downloadError, uploadError).firstOrNull { it.message.isNotEmpty() }?.message
    val failureMessage get() = listOf(downloadError, uploadError)
        .firstOrNull { it.message.isNotEmpty() && !it.retryable && it.status != 401 }?.message
}

internal class SyncDatabase(
    val account: AccountKey,
    private val path: File,
    identity: String,
    context: Context,
    baseURL: HttpUrl,
    environment: PebbleEnvironment,
    private val parameters: Map<String, JSONValue>,
    private val includeDefaultStreams: Boolean,
    private val syncOnWrite: Boolean,
    private val auth: AuthClient,
    private val scope: CoroutineScope,
) {
    private val mutex = Mutex()
    private var profileCache: UserProfileCache? = null
    private val wake = Channel<Unit>(Channel.CONFLATED)
    private val dataWake = Channel<Unit>(Channel.CONFLATED)
    private val sharedDataWake = Channel<Unit>(Channel.CONFLATED)
    private val sharedSettingWake = Channel<Unit>(Channel.CONFLATED)
    private val updates = MutableStateFlow(0L)
    private val versions = MutableStateFlow<ObservationVersion?>(null)
    private val status = MutableStateFlow(DatabaseSyncStatus())
    private val events = MutableSharedFlow<DatabaseEvent>(extraBufferCapacity = 32, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    private val open = MutableStateFlow(true)
    private val native = localCall {
        SyncBridge.open(path.absolutePath, identity, baseURL.toString(), environment.wireName, Wake { dataChanged ->
            if (dataChanged) dataWake.trySend(Unit)
            wake.trySend(Unit)
        })
    }

    private val signals = DatabaseSignals(context, identityHash(identity)) { setting ->
        if (setting) sharedSettingWake.trySend(Unit) else sharedDataWake.trySend(Unit)
    }
    private var enabled = localCall { native.syncEnabled() }
    private var requested = false
    private var token: String? = null
    private var connection = 0L
    private var pauses = 0L
    private var cacheGeneration = 0L
    private var lastApplied = 0L
    private var lastAppliedRows = CheckpointRows()
    private var warnings = 0L
    private var failures = 0L
    private var refreshRetry = false
    private var lastError: String? = null
    private var credentialTimer: Job? = null
    private var refresh: Job? = null
    private var refreshError: String? = null
    private val handles = linkedMapOf<DatabaseSubscriptionHandle, Long?>()

    private val observer = scope.launch(Dispatchers.IO) {
        launch { consume(dataWake) { publishVersions(native); signals.dataChanged() } }
        launch { consume(sharedDataWake) { publishVersions(native); native.wakeUpload(); wake.trySend(Unit) } }
        launch { consume(sharedSettingWake) { applySyncSetting(native.syncEnabled()); wake.trySend(Unit) } }
    }
    private suspend fun consume(channel: Channel<Unit>, action: () -> Unit) {
        for (signal in channel) {
            try { runNative { action() } }
            catch (_: PebbleException.AccountMismatch) { break }
            catch (error: PebbleException.Database) { events.tryEmit(DatabaseEvent.Failed(error.message.orEmpty())) }
        }
    }
    private val coordinator = scope.launch(Dispatchers.IO) {
        coroutineScope {
            launch { auth.states.map { it.session?.accessToken }.distinctUntilChanged().collect { wake.trySend(Unit) } }
            for (signal in wake) {
                try { runNative { tick() } }
                catch (_: PebbleException.AccountMismatch) { break }
                catch (error: PebbleException.Database) {
                    if (lastError != error.message) events.tryEmit(DatabaseEvent.Failed(error.message.orEmpty()))
                    lastError = error.message
                    armTimer(5_000L)
                }
            }
        }
    }

    init { wake.trySend(Unit) }

    private fun checkAccount() {
        if (!open.value || auth.states.value.account != account) throw PebbleException.AccountMismatch()
    }

    suspend fun <T> runNative(operation: (NativeClient) -> T): T = withContext(Dispatchers.IO) {
        mutex.withLock {
            checkAccount()
            val value = localCall { operation(native) }
            checkAccount()
            value
        }
    }

    suspend fun <T> withUserProfiles(operation: (UserProfileCache) -> T): T = withContext(Dispatchers.IO) {
        mutex.withLock {
            checkAccount()
            val cache = profileCache ?: UserProfileCache.open(path).also { profileCache = it }
            operation(cache).also { checkAccount() }
        }
    }

    suspend fun close() = withContext(Dispatchers.IO) {
        mutex.withLock {
            if (!open.value) return@withLock
            open.value = false
            profileCache?.close()
            profileCache = null
            versions.value = null
            stopInternal()
            handles.keys.forEach { it.transition(DatabaseSubscriptionState.Unsubscribed) }
            handles.clear()
            wake.close()
            dataWake.close()
            sharedDataWake.close()
            sharedSettingWake.close()
            signals.close()
            observer.cancel()
            coordinator.cancel()
            localCall { native.close() }
            update()
        }
    }

    suspend fun start() = runNative { requested = true; wake.trySend(Unit); Unit }
    suspend fun stop() = withContext(Dispatchers.IO) {
        mutex.withLock { if (open.value) stopInternal() }
    }

    private fun stopInternal() {
        requested = false
        connection++
        token = null
        refreshRetry = false
        refreshError = null
        refresh?.cancel()
        refresh = null
        credentialTimer?.cancel()
        credentialTimer = null
        native.stop()
        publishStatus(readStatus())
        update()
    }

    suspend fun setSyncEnabled(value: Boolean) = runNative {
        val changed = it.syncEnabled() != value
        if (changed) it.setSyncEnabled(value)
        if (value) requested = true
        applySyncSetting(value)
        if (changed) signals.settingChanged()
        wake.trySend(Unit)
        Unit
    }

    private fun applySyncSetting(value: Boolean) {
        if (enabled && !value) {
            pauses++
            val resumeWhenEnabled = requested
            stopInternal()
            requested = resumeWhenEnabled
        }
        enabled = value
        publishStatus(readStatus())
        update()
    }

    private fun requireEnabled() { if (!enabled) throw PebbleException.SyncPaused() }

    private fun startNative() {
        if (!enabled || !requested || token == null) return
        val options = JsonObject(mapOf(
            "streams" to JsonObject(mapOf("include_defaults" to JsonPrimitive(includeDefaultStreams))),
            "parameters" to JsonObject(parameters),
            "active_subscriptions" to JsonArray(activeIDs().map(::JsonPrimitive)),
        ))
        native.start(options.toString(), connection)
    }

    private fun activeIDs() = handles.values.filterNotNull().distinct().sorted()
    private fun restartSubscriptions() {
        if (token != null && !native.updateSubscriptions(wire.encodeToString(activeIDs()))) startNative()
    }

    private fun armTimer(milliseconds: Long) {
        credentialTimer?.cancel()
        credentialTimer = scope.launch {
            delay(milliseconds.coerceAtLeast(1))
            wake.trySend(Unit)
        }
    }

    private fun tick() {
        val nativeStatus = readStatus()
        if (enabled && requested) {
            val credentials = auth.currentSession ?: throw PebbleException.AccountMismatch()
            val needsRefresh = credentials.expiresAt <= Instant.now().epochSecond ||
                (token == credentials.accessToken && (nativeStatus.needsCredentials || warnings < nativeStatus.credentialWarnings))
            if (needsRefresh) {
                if (refresh == null) beginRefresh(credentials)
            } else if (token != credentials.accessToken) {
                warnings = nativeStatus.credentialWarnings
                val newConnection = token == null
                native.credentials(credentials.accessToken, credentials.keyID, credentials.signingKey)
                token = credentials.accessToken
                refreshRetry = false
                refreshError = null
                armTimer((credentials.expiresAt - Instant.now().epochSecond) * 1_000)
                if (newConnection) {
                    try { startNative() }
                    catch (failure: Exception) { token = null; throw failure }
                }
            }
        }
        val value = readStatus()
        publishStatus(value)
        publishSubscriptionStatus(value)
        val error = value.failureMessage ?: refreshError
        if (value.store.failed > failures) events.tryEmit(DatabaseEvent.Failed("有离线写入被服务端拒绝，可在同步失败记录中查看"))
        failures = value.store.failed
        if (error != null && error != lastError) events.tryEmit(DatabaseEvent.Failed(error))
        lastError = error
        update()
    }

    private fun beginRefresh(credentials: AuthSession) {
        val generation = connection
        refresh = scope.launch {
            var failure: Exception? = null
            try { auth.refreshIfCurrent(credentials) }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) { failure = error }
            withContext(Dispatchers.IO) {
                mutex.withLock {
                    if (!open.value || generation != connection || !enabled || auth.states.value.account != account) return@withLock
                    refreshRetry = failure != null
                    refreshError = failure?.takeUnless { it.isRetryableConnection() }?.message
                    if (failure != null) {
                        wake.trySend(Unit)
                    } else {
                        refresh = null
                        wake.trySend(Unit)
                    }
                }
            }
            if (failure != null) {
                delay(5_000L)
                mutex.withLock {
                    if (generation == connection) { refresh = null; wake.trySend(Unit) }
                }
            }
        }
    }

    private fun readStatus(): EngineStatus = wire.decodeFromString(native.status())
    private fun publishStatus(value: EngineStatus) {
        val previous = status.value
        val retrying = enabled && requested && (value.retrying || refreshRetry || value.needsCredentials)
        val connected = enabled && requested && value.store.connected
        val connecting = enabled && requested && !connected && (value.store.connecting || token == null) && !retrying
        status.value = DatabaseSyncStatus(enabled, connected, connecting, retrying,
            enabled && value.uploading, value.store.queued, value.store.failed,
            value.uploadError.takeIf { enabled && it.message.isNotEmpty() },
            value.downloadError.takeIf { enabled && it.message.isNotEmpty() },
            value.store.downloading.takeIf { enabled }, value.store.priorities, value.store.streams)
        if (previous.retrying != retrying) events.tryEmit(DatabaseEvent.ConnectionRetrying(retrying))
    }

    private fun publishSubscriptionStatus(value: EngineStatus) {
        val reconnecting = enabled && requested &&
            (value.downloadError.retryable || value.downloadError.status == 401 || refreshRetry)
        val checkpoint = value.applied?.takeIf { lastApplied < value.updates }
        val summary = checkpoint?.checkpointRows?.since(lastAppliedRows)
        if (checkpoint != null && summary != null) {
            lastApplied = value.updates
            lastAppliedRows = checkpoint.checkpointRows
            events.tryEmit(DatabaseEvent.Applied(summary))
        }
        for ((handle, id) in handles) {
            if (id == null) continue
            val error = value.applied?.subscriptionErrors?.get(id)
            val current = handle.state.value
            handle.transition(when {
                error != null -> DatabaseSubscriptionState.Failed(error)
                reconnecting -> DatabaseSubscriptionState.Reconnecting
                summary != null -> DatabaseSubscriptionState.Active
                current is DatabaseSubscriptionState.Reconnecting && value.applied != null -> DatabaseSubscriptionState.Active
                value.store.downloading != null -> DatabaseSubscriptionState.Syncing
                current is DatabaseSubscriptionState.Active || current is DatabaseSubscriptionState.Failed -> current
                else -> DatabaseSubscriptionState.Connecting
            })
            if (summary != null && error == null) handle.applied(summary)
        }
    }

    suspend fun subscribe(selection: DatabaseSubscription): DatabaseSubscriptionHandle = runNative {
        val id = it.subscribe(wire.encodeToString(selection.copy(parameters = selection.parameters?.toSortedMap())))
        val same = handles.filter { (handle, binding) -> binding == id || (binding == null && matches(handle.subscription, selection)) }
        same.keys.forEach { handle -> handles[handle] = id }
        val created = DatabaseSubscriptionHandle(UUID.randomUUID(), selection, this)
        handles[created] = id
        same.keys.firstOrNull()?.let { handle -> created.transition(handle.state.value) }
        requested = true
        restartSubscriptions()
        wake.trySend(Unit)
        created
    }

    private fun matches(first: DatabaseSubscription, second: DatabaseSubscription) =
        first.stream == second.stream && first.parameters == second.parameters

    suspend fun unsubscribe(handle: DatabaseSubscriptionHandle, all: Boolean) {
        if (!open.value || auth.states.value.account != account) return
        runNative {
            val targets = if (all) handles.keys.filter { matches(it.subscription, handle.subscription) } else listOf(handle)
            if (all) targets.mapNotNull { handles[it] }.distinct().forEach(it::unsubscribe)
            targets.forEach { target -> handles.remove(target); target.transition(DatabaseSubscriptionState.Unsubscribed) }
            restartSubscriptions()
        }
    }

    suspend fun subscriptionRows(handle: DatabaseSubscriptionHandle, table: String) = runNative {
        val id = handles[handle] ?: return@runNative emptyList()
        decodeRows(it.streamRows(table, id))
    }

    suspend fun <T> write(queued: (T) -> Boolean = { false }, operation: (NativeClient) -> T): T = runNative {
        operation(it).also { value -> localCommit(queued(value)) }
    }

    private fun localCommit(queued: Boolean) {
        publishVersions(native)
        signals.dataChanged()
        if (queued && syncOnWrite) requested = true
        if (queued) native.wakeUpload()
        publishStatus(readStatus())
        wake.trySend(Unit)
        update()
    }

    private fun publishVersions(client: NativeClient) {
        val previous = versions.value
        var version = wire.decodeFromString<ObservationVersion>(client.observationVersion())
        if (previous == null || previous.schema != version.schema) {
            client.trackApplicationTables()
            version = wire.decodeFromString(client.observationVersion())
        }
        versions.value = version
        if (previous != null) {
            val changed = (previous.tables.keys + version.tables.keys)
                .filter { previous.tables[it] != version.tables[it] }
                .map { it.removePrefix("pebble_sync_data_local__").removePrefix("pebble_sync_data__") }.toSet()
            if (changed.isNotEmpty()) events.tryEmit(DatabaseEvent.TablesChanged(changed))
        }
    }

    suspend fun snapshot(statements: List<DatabaseSQL>, observe: Boolean): Snapshot = runNative {
        if (observe && versions.value == null) publishVersions(it)
        wire.decodeFromString(it.read(wire.encodeToString(statements), observe))
    }

    fun watch(statements: List<DatabaseSQL>): Flow<List<List<DatabaseRow>>> = flow {
        var snapshot = snapshot(statements, true)
        emit(snapshot.rows)
        versions.takeWhile { open.value && it != null }.collect { version ->
            if (version != null && version.differs(snapshot.version, snapshot.dependencies)) {
                val next = snapshot(statements, true)
                if (snapshot.rows != next.rows) emit(next.rows)
                snapshot = next
            }
        }
    }

    suspend fun query(statement: DatabaseSQL) = runNative {
        val outcome = wire.decodeFromString<QueryResult>(it.query(wire.encodeToString(statement)))
        if (outcome.wrote) localCommit(queued = readStatus().store.queued != 0L)
        outcome.rows
    }

    suspend fun execute(mutation: DatabaseMutation): MutationResult = runNative { bridge ->
        val kind = when (mutation.operation) {
            "create" -> "PUT"
            "update" -> "PATCH"
            "delete" -> "DELETE"
            else -> throw PebbleException.Database("该操作不支持离线 CRUD")
        }
        val id = mutation.id?.takeIf(String::isNotEmpty) ?: if (kind == "PUT") SyncBridge.newID()
            else throw PebbleException.Database("修改需要记录 ID")
        val entry = JsonObject(mapOf(
            "action" to JsonPrimitive(kind),
            "collection" to JsonPrimitive(mutation.collection),
            "row_id" to JsonPrimitive(id),
            "values" to canonicalJSON(JsonObject(mutation.data.orEmpty())),
        ))
        val transaction = bridge.mutate(entry.toString())
        localCommit(transaction != 0L)
        events.tryEmit(DatabaseEvent.Applied(if (kind == "DELETE") DatabaseSyncSummary(0, 1) else DatabaseSyncSummary(1, 0)))
        MutationResult(id, mutation.collection, mutation.operation, false)
    }

    fun events(): Flow<DatabaseEvent> = untilClosed(events)
    suspend fun statuses(): Flow<DatabaseSyncStatus> {
        currentStatus()
        return untilClosed(status)
    }
    suspend fun currentStatus() = runNative { publishStatus(readStatus()); status.value }

    private fun <T> untilClosed(values: Flow<T>): Flow<T> = kotlinx.coroutines.flow.channelFlow {
        launch { open.first { !it }; close() }
        values.collect { send(it) }
    }

    suspend fun syncInBackground() = runNative {
        requireEnabled()
        requested = true
        it.wakeUpload()
        wake.trySend(Unit)
        Unit
    }

    suspend fun synchronize(): DatabaseSyncSummary {
        val initial = runNative {
            requireEnabled()
            val value = readStatus()
            requested = true
            startNative()
            wake.trySend(Unit)
            Triple(value, connection, pauses)
        }
        return awaitUpdate(30_000, "等待同步检查点超时") {
            requireSameConnection(initial.second, initial.third)
            val value = readStatus()
            if (value.store.failed > initial.first.store.failed) throw PebbleException.Database("有离线写入被服务端拒绝")
            value.applied?.takeIf {
                value.updates > initial.first.updates && value.store.queued == 0L &&
                    value.store.target >= 0 && it.applied >= value.store.target
            }?.checkpointRows?.since(initial.first.store.checkpointRows)
        }
    }

    suspend fun requestCheckpoint(): DatabaseCheckpointRequest {
        val captured = runNative { requireEnabled(); Triple(connection, pauses, cacheGeneration) }
        awaitUpdate(30_000, "等待同步连接超时") {
            requireSameConnection(captured.first, captured.second)
            token?.let { true }
        }
        val id = try {
            withContext(Dispatchers.IO) { localCall { native.requestCheckpoint(captured.first).toLong() } }
        } catch (error: PebbleException.Database) {
            runNative { requireSameConnection(captured.first, captured.second) }
            throw error
        }
        return runNative {
            requireSameConnection(captured.first, captured.second)
            requireCache(captured.third)
            DatabaseCheckpointRequest(id, captured.third, this)
        }
    }

    suspend fun checkpointHasSynced(id: Long, generation: Long) = runNative {
        requireCache(generation)
        (readStatus().store.checkpoint ?: 0) >= id
    }

    suspend fun waitForCheckpoint(id: Long, generation: Long, timeout: Duration?) {
        val before = runNative { connection to pauses }
        awaitUpdate(timeout?.inWholeMilliseconds, "等待同步检查点超时") {
            requireCache(generation)
            val value = readStatus()
            if ((value.store.checkpoint ?: 0) >= id) true
            else {
                requireSameConnection(before.first, before.second)
                value.errorMessage?.let { throw PebbleException.Database(it) }
                null
            }
        }
    }

    private fun requireSameConnection(generation: Long, pause: Long) {
        if (pause != pauses || !enabled) throw PebbleException.SyncPaused()
        if (connection != generation || !requested) throw PebbleException.Database("同步连接已断开")
    }
    private fun requireCache(generation: Long) {
        if (generation != cacheGeneration) throw PebbleException.Database("检查点已随缓存清空")
    }

    private suspend fun <T : Any> awaitUpdate(timeoutMillis: Long?, message: String, test: () -> T?): T {
        suspend fun wait(): T {
            var value: T? = null
            updates.first {
                value = runNative { test() }
                value != null
            }
            return checkNotNull(value)
        }
        return if (timeoutMillis == null) wait()
            else withTimeoutOrNull(timeoutMillis) { wait() } ?: throw PebbleException.Database(message)
    }

    suspend fun clearCache(clearLocal: Boolean, soft: Boolean, discardPending: Boolean) = runNative {
        val wasRunning = requested
        stopInternal()
        try {
            it.clear(clearLocal, soft, discardPending)
        } catch (failure: Exception) {
            requested = wasRunning
            wake.trySend(Unit)
            throw failure
        }
        cacheGeneration++
        handles.replaceAll { handle, _ -> handle.transition(DatabaseSubscriptionState.Connecting); null }
        localCommit(false)
    }

    suspend fun triggerResync(clearProgress: Boolean, redownload: Boolean) = runNative {
        requireEnabled()
        it.stop()
        try {
            it.triggerResync(clearProgress, redownload)
            localCommit(false)
        } finally {
            startNative()
        }
    }

    private fun update() { updates.update { it + 1 } }
}

private fun decodeRows(raw: String): List<DatabaseRow> = wire.decodeFromString(raw)

private inline fun <T> localCall(block: () -> T): T = try { block() }
catch (error: CancellationException) { throw error }
catch (error: PebbleException) { throw error }
catch (error: Exception) { throw PebbleException.Database(error.message.orEmpty(), error) }
