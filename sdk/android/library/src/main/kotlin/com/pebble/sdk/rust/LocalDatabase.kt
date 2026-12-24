package com.pebble.sdk.rust

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map

class LocalDatabase private constructor(private val native: LocalDatabaseHandle) : AutoCloseable {
    companion object {
        suspend fun open(path: String, owner: String): LocalDatabase =
            LocalDatabase(LocalDatabaseHandle.open(path, owner))
    }

    override fun close() {
        native.shutdown()
    }

    suspend fun query(statement: SqlStatement): SqlRowSet = cancellable { native.query(statement, it) }

    suspend fun readSnapshot(statements: List<SqlStatement>): List<SqlRowSet> =
        cancellable { native.readSnapshot(statements, it) }

    suspend fun writeTransaction(statements: List<SqlStatement>): SqlWriteResult =
        cancellable { native.writeTransaction(statements, it) }

    fun watchSnapshot(statements: List<SqlStatement>): Flow<List<SqlRowSet>> = flow {
        native.watchSnapshot(statements).use { observer ->
            try {
                while (true) emit(observer.next() ?: break)
            } finally {
                observer.cancel()
            }
        }
    }

    fun watch(statement: SqlStatement): Flow<SqlRowSet> = watchSnapshot(listOf(statement)).map { it.single() }

    private suspend fun <T> cancellable(operation: suspend (SqlCancellation) -> T): T =
        SqlCancellation().use { token ->
            try {
                operation(token)
            } finally {
                token.cancel()
            }
        }
}
