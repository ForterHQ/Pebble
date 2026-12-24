package com.pebble.sdk

import com.pebble.sdk.rust.PebbleReplica
import com.pebble.sdk.rust.SqlRowSet
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.withContext

class DatabaseClient internal constructor(private val auth: AuthClient) {
    internal suspend fun replica(): PebbleReplica = rust { auth.service().activeReplica() }

    suspend fun openDemo() = rust { auth.service().demo() }

    suspend fun syncEnabled(): Boolean = rust { replica().use { it.syncEnabled() } }

    suspend fun setSyncEnabled(value: Boolean) = rust { auth.service().setSyncEnabled(value) }

    suspend fun synchronize() = rust { auth.service().synchronize() }

    suspend fun configureSchema(schema: ReplicaSchema) =
        rust { replica().use { it.configureSchema(wire.encodeToString(schema).encodeToByteArray()) } }

    suspend fun mutate(mutation: ReplicaMutation): String =
        rust { replica().use { it.mutate(wire.encodeToString(mutation).encodeToByteArray()) } }

    suspend fun writeTransaction(mutations: List<ReplicaMutation>): Long =
        rust { replica().use { it.write(wire.encodeToString(mutations).encodeToByteArray()).toLong() } }

    suspend fun writeSqlTransaction(statements: List<DatabaseSQL>): Long =
        rust { replica().use { it.writeTransaction(statements).toLong() } }

    suspend fun query(statement: DatabaseSQL): SqlRowSet = readSnapshot(listOf(statement)).single()

    suspend fun readSnapshot(statements: List<DatabaseSQL>): List<SqlRowSet> =
        withContext(Dispatchers.Default) { rust { replica().use { it.querySnapshot(statements) } } }

    fun watchSnapshot(statements: List<DatabaseSQL>): Flow<List<SqlRowSet>> = flow {
        rust {
            val observation = replica().use { it.watchSnapshot(statements) }
            observation.use { observer ->
                try {
                    while (true) emit(observer.next() ?: break)
                } finally { observer.cancel() }
            }
        }
    }.flowOn(Dispatchers.Default)

    fun syncStatuses(): Flow<DatabaseSyncStatus> = flow {
        rust {
            val observation = replica().use { it.statusObservation() }
            observation.use { observer ->
                while (true) {
                    val state = observer.next()
                    emit(DatabaseSyncStatus(syncEnabled = state.syncEnabled, connected = state.connected,
                        connecting = state.running && !state.connected && state.error == null,
                        retrying = state.retrying, queuedTransactions = state.queuedTransactions,
                        failedTransactions = state.failedTransactions,
                        uploadError = state.latestRejection?.let { DatabaseSyncError(422, it, false) },
                        downloadError = state.error?.let { DatabaseSyncError(0, it, state.retrying) }))
                }
            }
        }
    }.distinctUntilChanged().flowOn(Dispatchers.Default)

    fun events(): Flow<DatabaseEvent> = flow {
        var failures: Long? = null
        var connectionError: String? = null
        syncStatuses().collect { state ->
            if (failures?.let { state.failedTransactions > it } == true) {
                state.uploadError?.let { emit(DatabaseEvent.Failed(it.message)) }
            }
            failures = state.failedTransactions
            val message = state.downloadError?.takeUnless(DatabaseSyncError::retryable)?.message
            if (message != null && message != connectionError) emit(DatabaseEvent.Failed(message))
            connectionError = message
        }
    }

    suspend fun syncFailures(limit: UInt = 1000u) = rust { replica().use { it.uploadFailures(limit) } }
}
